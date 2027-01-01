// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger"
	"github.com/dagucloud/dagu/v3/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/service/frontend/extauthz"
	"github.com/dagucloud/dagu/v3/internal/service/namespaceaccess"
	"github.com/go-chi/chi/v5"
)

// WithExternalAuthorizer enables the external authorization hook
// (auth.external) on the REST API.
func WithExternalAuthorizer(authz *extauthz.Authorizer) APIOption {
	return func(a *API) {
		a.externalAuthz = authz
	}
}

var (
	errExternalDenied = &Error{
		HTTPStatus: http.StatusForbidden,
		Code:       api.ErrorCodeForbidden,
		Message:    "Denied by the external authorization policy",
	}
	errExternalUnavailable = &Error{
		HTTPStatus: http.StatusServiceUnavailable,
		Code:       api.ErrorCodeInternalError,
		Message:    "The external authorization policy gave no decision; see the server log",
	}
	errExternalNotLicensed = &Error{
		HTTPStatus: http.StatusForbidden,
		Code:       api.ErrorCodeForbidden,
		Message:    "External authorization requires an active Dagu license or trial",
	}
)

// externalCheckError returns the answer to a failed external check: 403 for
// a policy denial or a license that does not enable the hook, and 503 when
// the PDP gave no decision. All deny.
func externalCheckError(err error) *Error {
	switch {
	case errors.Is(err, extauthz.ErrDenied):
		return errExternalDenied
	case errors.Is(err, extauthz.ErrUnlicensed):
		return errExternalNotLicensed
	default:
		return errExternalUnavailable
	}
}

// externalScope tells which resource an external check is asked on.
type externalScope int

const (
	// scopeServer is the server.
	scopeServer externalScope = iota
	// scopeNamespace is the namespace the request addresses, or the server for
	// an operation that takes no namespace or a search of every namespace.
	scopeNamespace
	// scopePathNamespace is the namespace of the namespace path parameter.
	scopePathNamespace
	// scopeWorkflow is the workflow of the fileName path parameter, with the
	// run of the dagRunId path parameter when the path has one.
	scopeWorkflow
	// scopeRun is the workflow of the name path parameter, which names the
	// workflow its runs are recorded under, with the run of the dagRunId
	// path parameter.
	scopeRun
	// scopeNewWorkflow is the workflow a create names in its body.
	scopeNewWorkflow
	// scopeRenamedWorkflow is the workflow a rename gives the file in its
	// body.
	scopeRenamedWorkflow
	// scopeRunAs is the workflow whose name a start or reschedule gives the
	// run in its body. The check applies only when that name differs from
	// the workflow of the path, since the run is then recorded under it. An
	// edit retry's handler checks the name instead, since its spec can set
	// the name too.
	scopeRunAs
	// scopeValidatedWorkflow is the workflow a validation names in its body,
	// or the namespace when it names none.
	scopeValidatedWorkflow
	// scopeModelChoicesWorkflow is the workflow whose model choices a
	// request reads, named by its dag query parameter.
	scopeModelChoicesWorkflow
	// scopeIdentityWorkflow is the workflow whose identity a setup or a test
	// names by dag in its body. For a body that names none, a setup is not
	// checked, and a test is on the namespace, whose tokens it sends.
	scopeIdentityWorkflow
	// scopeIdentityTarget is the namespace whose workflows can send their
	// tokens to the target of an identity connection. The check applies only
	// to a request that sets one.
	scopeIdentityTarget
)

// externalCheck is one action the PDP must allow on the resource of scope.
type externalCheck struct {
	action extauthz.Action
	scope  externalScope
}

// externalPublicKey marks the context of a request that needs no credential,
// such as the health check or an incoming webhook.
type externalPublicKey struct{}

// isExternalPublic reports whether externalIdentityMiddleware let the request
// of ctx through without a token.
func isExternalPublic(ctx context.Context) bool {
	public, _ := ctx.Value(externalPublicKey{}).(bool)
	return public
}

// externalAuthorizationMiddleware asks the PDP the checks of each REST
// operation before it runs. The subject comes from
// externalIdentityMiddleware. takesNamespace holds the IDs of the operations
// that take the namespace parameter, and derived the checks of the operations
// that externalOperations does not list. An operation in neither is denied.
func (a *API) externalAuthorizationMiddleware(takesNamespace map[string]bool, derived map[string][]externalCheck) api.StrictMiddlewareFunc {
	return func(next api.StrictHandlerFunc, operationID string) api.StrictHandlerFunc {
		if a.externalAuthz == nil {
			return next
		}
		checks, mapped := externalOperations[operationID]
		if !mapped {
			checks, mapped = derived[operationID]
		}
		takes := takesNamespace[operationID]
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			if isExternalPublic(ctx) {
				return next(ctx, w, r, request)
			}
			subject, ok := extauthz.SubjectFromContext(ctx)
			if !ok {
				return nil, errAuthRequired
			}
			if !mapped {
				logger.Error(ctx, "External authorization has no action for the operation; denying it",
					tag.Operation(operationID))
				return nil, errExternalDenied
			}
			if err := a.requireExternalChecks(ctx, subject, r, request, checks, takes); err != nil {
				return nil, err
			}
			return next(ctx, w, r, request)
		}
	}
}

// requireExternalChecks asks the PDP each of checks for a request of subject.
// r may be nil when no check has a scope that the path of the request names.
func (a *API) requireExternalChecks(ctx context.Context, subject extauthz.Subject, r *http.Request, request any, checks []externalCheck, takesNamespace bool) error {
	for _, check := range checks {
		resource, applies := a.externalResource(ctx, r, request, check.scope, takesNamespace)
		if !applies {
			continue
		}
		if err := a.checkExternal(ctx, subject, check.action, resource); err != nil {
			return externalCheckError(err)
		}
	}
	return nil
}

// requireExternalIdentityAccess asks the PDP the checks of operationID, the
// REST operation that sets up or tests an identity, for a caller outside REST,
// where the hook asks only for the surface, such as mcp.use. It passes a
// request without a subject; see externalSubject.
func (a *API) requireExternalIdentityAccess(ctx context.Context, operationID string, request any) error {
	subject, ok := a.externalSubject(ctx)
	if !ok {
		return nil
	}
	return a.requireExternalChecks(ctx, subject, nil, request, externalOperations[operationID], true)
}

// externalResource returns the resource a check of scope is asked on for a
// request, and false when the check does not apply to it. takesNamespace
// tells whether the request's operation takes the namespace parameter.
func (a *API) externalResource(ctx context.Context, r *http.Request, request any, scope externalScope, takesNamespace bool) (extauthz.Resource, bool) {
	namespaceResource := func() extauthz.Resource {
		if !takesNamespace || a.searchesAllNamespaces(ctx) {
			return extauthz.ServerResource()
		}
		return extauthz.NamespaceResource(externalNamespaceName(ctx))
	}
	switch scope {
	case scopeServer:
		return extauthz.ServerResource(), true
	case scopeNamespace:
		return namespaceResource(), true
	case scopePathNamespace:
		return extauthz.NamespaceResource(a.externalNamedNamespace(ctx, pathParam(r, namespaceParam))), true
	case scopeWorkflow:
		return externalWorkflow(ctx, pathParam(r, "fileName"), pathParam(r, "dagRunId")), true
	case scopeRun:
		return externalWorkflow(ctx, pathParam(r, "name"), pathParam(r, "dagRunId")), true
	case scopeNewWorkflow:
		if req, ok := request.(api.CreateNewDAGRequestObject); ok && req.Body != nil {
			return externalWorkflow(ctx, string(req.Body.Name), ""), true
		}
	case scopeRenamedWorkflow:
		if req, ok := request.(api.RenameDAGRequestObject); ok && req.Body != nil {
			return externalWorkflow(ctx, req.Body.NewFileName, ""), true
		}
	case scopeRunAs:
		name := runAsName(request)
		source := pathParam(r, "fileName")
		if source == "" {
			source = pathParam(r, "name")
		}
		if name == "" || fileutil.TrimYAMLFileExtension(name) == fileutil.TrimYAMLFileExtension(source) {
			return extauthz.Resource{}, false
		}
		return externalWorkflow(ctx, name, ""), true
	case scopeValidatedWorkflow:
		if req, ok := request.(api.ValidateDAGSpecRequestObject); ok && req.Body != nil && valueOf(req.Body.Name) != "" {
			return externalWorkflow(ctx, *req.Body.Name, ""), true
		}
	case scopeModelChoicesWorkflow:
		if req, ok := request.(api.ListModelChoicesRequestObject); ok {
			return externalWorkflow(ctx, req.Params.Dag, ""), true
		}
	case scopeIdentityWorkflow:
		switch req := request.(type) {
		case api.GetIdentitySetupRequestObject:
			if req.Body == nil || valueOf(req.Body.Dag) == "" {
				return extauthz.Resource{}, false
			}
			return externalWorkflow(ctx, *req.Body.Dag, ""), true
		case api.TestIdentityRequestObject:
			if req.Body != nil && valueOf(req.Body.Dag) != "" {
				return externalWorkflow(ctx, *req.Body.Dag, ""), true
			}
		}
	case scopeIdentityTarget:
		return namespaceResource(), setsIdentityTarget(request)
	}
	// A body that names no workflow is asked on its namespace, which only a
	// grant on every workflow of the namespace allows.
	return namespaceResource(), true
}

// setsIdentityTarget reports whether request creates an identity connection or
// changes the target of one.
func setsIdentityTarget(request any) bool {
	switch req := request.(type) {
	case api.CreateConnectionRequestObject:
		return req.Body != nil && req.Body.Identity != nil
	case api.UpdateConnectionRequestObject:
		return req.Body != nil && req.Body.Identity != nil
	}
	return false
}

// externalSubject returns the subject the hook verified for the request of
// ctx. It returns false when the hook is off, and for a request that reached
// the API through none of the hook's gates, such as a call from Dagu Cloud.
func (a *API) externalSubject(ctx context.Context) (extauthz.Subject, bool) {
	if a.externalAuthz == nil {
		return extauthz.Subject{}, false
	}
	return extauthz.SubjectFromContext(ctx)
}

// requireExternalLibraryWrite asks the PDP whether the caller of ctx may
// change the definition of the library workflow called name. It passes a
// request without a subject; see externalSubject.
func (a *API) requireExternalLibraryWrite(ctx context.Context, name string) error {
	subject, ok := a.externalSubject(ctx)
	if !ok {
		return nil
	}
	resource := extauthz.LibraryWorkflowResource(fileutil.TrimYAMLFileExtension(name))
	if err := a.checkExternal(ctx, subject, extauthz.ActionWorkflowsWrite, resource); err != nil {
		return externalCheckError(err)
	}
	return nil
}

// requireExternalWorkflowWrite asks the PDP whether the caller of ctx may
// change the workflow called name in the namespace the request addresses,
// for a request whose path does not name the workflow, such as one for its
// file. It passes a request without a subject; see externalSubject.
func (a *API) requireExternalWorkflowWrite(ctx context.Context, name string) error {
	subject, ok := a.externalSubject(ctx)
	if !ok {
		return nil
	}
	if err := a.checkExternal(ctx, subject, extauthz.ActionWorkflowsWrite, externalWorkflow(ctx, name, "")); err != nil {
		return externalCheckError(err)
	}
	return nil
}

// requireExternalServerUpgrade asks the PDP whether the caller of ctx may
// upgrade the server, for a caller outside REST, where the hook asks only for
// the surface, such as mcp.use. It passes a request without a subject; see
// externalSubject.
func (a *API) requireExternalServerUpgrade(ctx context.Context) error {
	subject, ok := a.externalSubject(ctx)
	if !ok {
		return nil
	}
	if err := a.checkExternal(ctx, subject, extauthz.ActionServerUpgrade, extauthz.ServerResource()); err != nil {
		return externalCheckError(err)
	}
	return nil
}

// requireExternalConnectionsWrite asks the PDP whether the caller of ctx may
// change the connections of the namespace the request addresses. It passes a
// request without a subject; see externalSubject.
func (a *API) requireExternalConnectionsWrite(ctx context.Context) error {
	subject, ok := a.externalSubject(ctx)
	if !ok {
		return nil
	}
	resource := extauthz.NamespaceResource(externalNamespaceName(ctx))
	if err := a.checkExternal(ctx, subject, extauthz.ActionConnectionsWrite, resource); err != nil {
		return externalCheckError(err)
	}
	return nil
}

// requireExternalRetryName asks the PDP whether the caller of ctx, which
// retries a run of the workflow called name with an edited spec, may also
// retry and write the workflow called runName, under which the retry
// records its run: the spec or dagName may name another workflow. It passes
// when both names address the same workflow, and a request without a
// subject; see externalSubject.
func (a *API) requireExternalRetryName(ctx context.Context, name, runName string) error {
	if runName == "" || fileutil.TrimYAMLFileExtension(runName) == fileutil.TrimYAMLFileExtension(name) {
		return nil
	}
	subject, ok := a.externalSubject(ctx)
	if !ok {
		return nil
	}
	resource := externalWorkflow(ctx, runName, "")
	for _, action := range []extauthz.Action{extauthz.ActionRunsRetry, extauthz.ActionWorkflowsWrite} {
		if err := a.checkExternal(ctx, subject, action, resource); err != nil {
			return externalCheckError(err)
		}
	}
	return nil
}

// externalWorkflow returns the resource of the workflow called name in the
// namespace the request of ctx addresses. A YAML extension is trimmed, since
// "report" and "report.yaml" address the same workflow.
func externalWorkflow(ctx context.Context, name, runID string) extauthz.Resource {
	return extauthz.WorkflowResource(extauthz.Workflow{
		Namespace: externalNamespaceName(ctx),
		Name:      fileutil.TrimYAMLFileExtension(name),
		Library:   inLibraryScope(ctx),
		RunID:     runID,
	})
}

// externalNamespaceName returns the name of the namespace a request addresses:
// the default namespace when it names none.
func externalNamespaceName(ctx context.Context) string {
	if scope, ok := namespaceScopeFrom(ctx); ok {
		return scope.Namespace.Name
	}
	return namespace.DefaultName
}

// runAsName returns the name a start or retry request gives its run in its
// body, or "" when it gives none.
func runAsName(request any) string {
	var name *string
	switch req := request.(type) {
	case api.ExecuteDAGRequestObject:
		if req.Body != nil {
			name = req.Body.DagName
		}
	case api.ExecuteDAGSyncRequestObject:
		if req.Body != nil {
			name = req.Body.DagName
		}
	case api.EnqueueDAGDAGRunRequestObject:
		if req.Body != nil {
			name = req.Body.DagName
		}
	case api.RescheduleDAGRunRequestObject:
		if req.Body != nil {
			name = req.Body.DagName
		}
	}
	return strings.TrimSpace(valueOf(name))
}

func pathParam(r *http.Request, name string) string {
	raw := chi.URLParam(r, name)
	if value, err := url.PathUnescape(raw); err == nil {
		return value
	}
	return raw
}

// externalIdentityMiddleware verifies the identity token of each request
// whose path isPublic does not match, before the API reads its body, and
// authorizes requests that are forwarded to a remote node, which the
// per-operation check never sees. isPublic is the matcher of the API's
// authentication, so the hook exempts exactly the requests it exempts.
func (a *API) externalIdentityMiddleware(isPublic func(path string) bool) func(http.Handler) http.Handler {
	if a.externalAuthz == nil {
		return func(next http.Handler) http.Handler { return next }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isPublic(r.URL.Path) {
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), externalPublicKey{}, true)))
				return
			}

			subject, err := a.externalAuthz.Authenticate(r)
			if err != nil {
				logger.Debug(r.Context(), "External identity token rejected", tag.Error(err))
				WriteErrorResponse(w, errAuthRequired)
				return
			}
			ctx := extauthz.WithSubject(r.Context(), subject)

			if isRemoteNodeRequest(r) {
				node := r.URL.Query().Get("remoteNode")
				if err := a.checkExternal(ctx, subject, extauthz.ActionRemoteNodesUse, extauthz.RemoteNodeResource(node)); err != nil {
					WriteErrorResponse(w, externalCheckError(err))
					return
				}
			}
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

// externalQuestion is one action the PDP is asked about on one resource.
type externalQuestion struct {
	action   extauthz.Action
	resource extauthz.Resource
}

// externalGrant is the question that let a subject open a stream, kept in
// the stream's context so that RecheckExternalStream can ask it again.
type externalGrant struct {
	subject  extauthz.Subject
	question externalQuestion
}

type externalGrantKey struct{}

// ExternalStreamAuthorization verifies the identity token of an event stream
// request and asks the PDP whether its subject may read the stream:
// stream.read on the namespace the stream names, or remote_nodes.use on the
// remote node the stream is forwarded to. It passes every request when the
// external authorization hook is off.
func (a *API) ExternalStreamAuthorization(next http.Handler) http.Handler {
	return a.externalSurfaceAuthorization(next, func(r *http.Request) externalQuestion {
		if isRemoteNodeRequest(r) {
			return externalQuestion{extauthz.ActionRemoteNodesUse, extauthz.RemoteNodeResource(r.URL.Query().Get("remoteNode"))}
		}
		name := a.externalNamedNamespace(r.Context(), r.URL.Query().Get(namespaceParam))
		return externalQuestion{extauthz.ActionStreamRead, extauthz.NamespaceResource(name)}
	})
}

// ExternalMCPAuthorization verifies the identity token of an MCP request and
// asks the PDP whether its subject may use the MCP tools: mcp.use on the
// server. It passes every request when the external authorization hook is
// off.
func (a *API) ExternalMCPAuthorization(next http.Handler) http.Handler {
	return a.externalSurfaceAuthorization(next, func(*http.Request) externalQuestion {
		return externalQuestion{extauthz.ActionMCPUse, extauthz.ServerResource()}
	})
}

// externalSurfaceAuthorization lets a request through to a surface that
// calls the API handlers directly when the PDP allows its subject the
// question that ask returns for it.
func (a *API) externalSurfaceAuthorization(next http.Handler, ask func(*http.Request) externalQuestion) http.Handler {
	if a.externalAuthz == nil {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		subject, err := a.externalAuthz.Authenticate(r)
		if err != nil {
			logger.Debug(r.Context(), "External identity token rejected", tag.Error(err))
			WriteErrorResponse(w, errAuthRequired)
			return
		}
		ctx := extauthz.WithSubject(r.Context(), subject)
		question := ask(r)
		if err := a.checkExternal(ctx, subject, question.action, question.resource); err != nil {
			WriteErrorResponse(w, externalCheckError(err))
			return
		}
		ctx = context.WithValue(ctx, externalGrantKey{}, externalGrant{subject: subject, question: question})
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// RecheckExternalStream asks the PDP again the question that let the caller
// of ctx open its event stream. It returns an error, which tells the caller
// that its access ended, once the PDP denies it or gives no decision, and
// nil for a stream that ExternalStreamAuthorization did not admit.
func (a *API) RecheckExternalStream(ctx context.Context) error {
	grant, ok := ctx.Value(externalGrantKey{}).(externalGrant)
	if !ok || a.externalAuthz == nil {
		return nil
	}
	if err := a.checkExternal(ctx, grant.subject, grant.question.action, grant.question.resource); err != nil {
		return errors.New("access to the event stream ended: " + externalStreamDenial(err))
	}
	return nil
}

// everyNamespaceNoticesQuestion is what the notices of every namespace need.
var everyNamespaceNoticesQuestion = externalQuestion{extauthz.ActionStreamRead, extauthz.ServerResource()}

// AuthorizeDAGRunNoticesTopic asks the PDP whether the caller of the event
// stream of ctx may read the notices of runs that identifier names: those
// of every namespace need stream.read on the server. It passes the notices
// of the stream's namespace, and a stream that ExternalStreamAuthorization
// did not admit.
func (a *API) AuthorizeDAGRunNoticesTopic(ctx context.Context, identifier string) error {
	if identifier != everyNamespaceNotices {
		return nil
	}
	grant, ok := ctx.Value(externalGrantKey{}).(externalGrant)
	if !ok || a.externalAuthz == nil {
		return nil
	}
	question := everyNamespaceNoticesQuestion
	if err := a.checkExternal(ctx, grant.subject, question.action, question.resource); err != nil {
		return errors.New("the notices of every namespace need stream.read on the server: " + externalStreamDenial(err))
	}
	return nil
}

// asEveryNamespaceNotices returns ctx of an event stream for a read of the
// notices of every namespace, which AuthorizeDAGRunNoticesTopic allowed on
// the server: a stream holds the topic only while the PDP allows it.
func asEveryNamespaceNotices(ctx context.Context) context.Context {
	grant, ok := ctx.Value(externalGrantKey{}).(externalGrant)
	if !ok {
		return ctx
	}
	grant.question = everyNamespaceNoticesQuestion
	return context.WithValue(ctx, externalGrantKey{}, grant)
}

// askedNamespace returns the caller's access to the namespace that the PDP
// was asked about for the request of ctx, once the request's namespace is
// resolved. It returns false for a request that the PDP was asked about on
// the server, or not at all. A REST operation is asked on the namespace that
// the request addresses, or on a workflow or run of it, and on the server
// when the request addresses none (externalResource). An event stream is
// asked on its namespace, and MCP on the server.
func (a *API) askedNamespace(ctx context.Context) (namespaceaccess.Access, bool) {
	if _, ok := a.externalSubject(ctx); !ok {
		return namespaceaccess.Access{}, false
	}
	if grant, ok := ctx.Value(externalGrantKey{}).(externalGrant); ok && grant.question.resource.Type == extauthz.ResourceTypeServer {
		return namespaceaccess.Access{}, false
	}
	return namespaceScopeFrom(ctx)
}

// externalStreamDenial tells the caller of an event stream why a failed
// external check denies it.
func externalStreamDenial(err error) string {
	switch {
	case errors.Is(err, extauthz.ErrDenied):
		return "the external authorization policy denies it"
	case errors.Is(err, extauthz.ErrUnlicensed):
		return "external authorization requires an active Dagu license or trial"
	default:
		return "the external authorization policy gave no decision; see the server log"
	}
}

// externalNamedNamespace returns the name of the namespace called name, as the
// API resolves the namespace of a request: the default namespace when name is
// empty. A name that resolves to no namespace is returned as given: a stream
// serves nothing for it, and the path of a sandbox of a namespace that no
// longer exists gives the ID of that namespace.
func (a *API) externalNamedNamespace(ctx context.Context, name string) string {
	if name == "" {
		return namespace.DefaultName
	}
	if access, err := a.namespaceAccessFor(ctx, name); err == nil {
		return access.Namespace.Name
	}
	return name
}

// checkExternal asks the PDP whether subject may take action on resource.
func (a *API) checkExternal(ctx context.Context, subject extauthz.Subject, action extauthz.Action, resource extauthz.Resource) error {
	return a.externalAuthz.Check(ctx, subject, action, resource)
}
