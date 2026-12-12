// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/project"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
	"github.com/dagucloud/dagu/v2/internal/service/projectaccess"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-chi/chi/v5"
)

const (
	// projectParam is the query parameter that names the project of a
	// request.
	projectParam = "project"
	// libraryParam is the query parameter that, set to true, addresses the
	// library DAGs that run in the project of a request.
	libraryParam = "library"
	// dagRunsPathPrefix starts the path of each operation on the runs of
	// the DAG that {name} names.
	dagRunsPathPrefix = "/dag-runs/{name}"
)

// While projects are on, a request reaches the API of the project it names:
//
//	request ──▶ dispatch: names a project?
//	              no  ──▶ default project's API; an operation that takes
//	                      project checks the caller's role there
//	              yes ──▶ that project's API, or 404 when the caller
//	                      cannot see the project
//	            library=true ──▶ the project's library API instead
//
// Each project's API holds that project's stores, so a handler reads and
// writes only the project the request addresses. A project's library API
// holds the library's DAGs and the runs of library DAGs in the project.

type (
	projectScopeKey struct{}
	libraryScopeKey struct{}
)

// inLibraryScope reports whether a request addresses the library DAGs of
// its project.
func inLibraryScope(ctx context.Context) bool {
	library, _ := ctx.Value(libraryScopeKey{}).(bool)
	return library
}

// withProjectScope returns ctx carrying the project a request addresses and
// the caller's role in it.
func withProjectScope(ctx context.Context, access projectaccess.Access) context.Context {
	return context.WithValue(ctx, projectScopeKey{}, access)
}

// projectScopeFrom returns the project a request addresses, when it names
// one or its operation takes project.
func projectScopeFrom(ctx context.Context) (projectaccess.Access, bool) {
	access, ok := ctx.Value(projectScopeKey{}).(projectaccess.Access)
	return access, ok
}

// WithProjectAPIs sets what serves the DAGs and runs of each project while
// projects are on. projects holds the projects a request may name. lookup
// returns the API of a registered project, the default one included, dags
// returns its DAG store, and library returns the API of the library DAGs
// that run in it. Each reports false while the project's stores are not
// open, as while the project is being deleted.
func WithProjectAPIs(
	projects project.Registry,
	lookup func(project.Project) (*API, bool),
	dags func(project.Project) (*persis.DAGRepository, bool),
	library func(project.Project) (*API, bool),
) APIOption {
	return func(a *API) {
		a.projectRequests = projectaccess.New(projects)
		a.projectAPIs = lookup
		a.projectDAGs = dags
		a.libraryAPIs = library
	}
}

// projectOperations tells the operations that take project apart from the
// others.
type projectOperations struct {
	// takes holds the IDs of the operations that take project.
	takes map[string]bool
	// library holds the IDs of the operations that take library.
	library map[string]bool
	// byRoute holds the ID of each operation by its method and path
	// template, such as "GET /dags/{fileName}".
	byRoute map[string]string
	// runs holds the IDs of the operations on the runs of a DAG, whose path
	// names the DAG with {name}.
	runs map[string]bool
}

func newProjectOperations(swagger *openapi3.T) projectOperations {
	ops := projectOperations{
		takes:   make(map[string]bool),
		library: make(map[string]bool),
		byRoute: make(map[string]string),
		runs:    make(map[string]bool),
	}
	for path, item := range swagger.Paths.Map() {
		for method, op := range item.Operations() {
			ops.byRoute[method+" "+path] = op.OperationID
			if strings.HasPrefix(path, dagRunsPathPrefix) {
				ops.runs[op.OperationID] = true
			}
			for _, param := range op.Parameters {
				if param.Value == nil || param.Value.In != openapi3.ParameterInQuery {
					continue
				}
				switch param.Value.Name {
				case projectParam:
					ops.takes[op.OperationID] = true
				case libraryParam:
					ops.library[op.OperationID] = true
				}
			}
		}
	}
	return ops
}

// refusal returns the error for a request to routes that sets param on an
// operation absent from takes, and nil for any other request.
func (ops projectOperations) refusal(routes http.Handler, r *http.Request, param string, takes map[string]bool) error {
	mux, ok := routes.(chi.Routes)
	if !ok {
		return nil
	}
	path := r.URL.Path
	if rctx := chi.RouteContext(r.Context()); rctx != nil && rctx.RoutePath != "" {
		path = rctx.RoutePath
	}
	id, ok := ops.byRoute[r.Method+" "+mux.Find(chi.NewRouteContext(), r.Method, path)]
	if !ok || takes[id] {
		return nil
	}
	hint := "this path serves no single project; remove project"
	if param == libraryParam {
		hint = "library applies to reading library DAGs and their runs, to starting, retrying, and stopping those runs, and to saving a library DAG's spec; remove library"
	}
	return &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message:    fmt.Sprintf("%s does not take the %s parameter: %s", id, param, hint),
	}
}

// singleValue returns the value of param in query, and whether query sets
// it. A parameter given more than once is refused, since the request would
// otherwise address only one of the values.
func singleValue(query url.Values, param string) (string, bool, error) {
	values, ok := query[param]
	switch {
	case !ok:
		return "", false, nil
	case len(values) > 1:
		return "", true, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    fmt.Sprintf("the %s parameter is given %d times: give it once", param, len(values)),
		}
	case len(values) == 0:
		return "", true, nil
	default:
		return values[0], true, nil
	}
}

// libraryRequested reports whether query sets library, and to true.
func libraryRequested(query url.Values) (requested, named bool, err error) {
	value, named, err := singleValue(query, libraryParam)
	if err != nil || !named {
		return false, named, err
	}
	library, err := strconv.ParseBool(value)
	if err != nil {
		return false, true, &Error{
			HTTPStatus: http.StatusBadRequest,
			Code:       api.ErrorCodeBadRequest,
			Message:    fmt.Sprintf("the %s parameter must be true or false, not %q", libraryParam, value),
		}
	}
	return library, true, nil
}

// refuseRemoteLibrary refuses a request that sets library and names a
// remote node. A node that does not keep library runs apart ignores library
// and would act on its own run of the same name.
func refuseRemoteLibrary(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		node := query.Get("remoteNode")
		if _, ok := query[libraryParam]; ok && node != "" && node != "local" {
			WriteErrorResponse(w, &Error{
				HTTPStatus: http.StatusBadRequest,
				Code:       api.ErrorCodeBadRequest,
				Message: fmt.Sprintf("the %s parameter is not served through remote nodes: send the request to the API of node %s itself",
					libraryParam, node),
			})
			return
		}
		next.ServeHTTP(w, r)
	})
}

// errNoLibrary answers a request for the library while no library is
// configured.
var errNoLibrary = &Error{
	HTTPStatus: http.StatusNotFound,
	Code:       api.ErrorCodeNotFound,
	Message:    "no library is configured: set paths.alt_dags_dir to the library's directory to read library DAGs and their runs",
}

// projectRoutes returns the handler of the API's routes, built once by
// build.
func (a *API) projectRoutes(build func(*API) http.Handler) http.Handler {
	a.routesOnce.Do(func() {
		a.routes = build(a)
	})
	return a.routes
}

// dispatchProjects serves a request that names a project with that
// project's API, and any other request with the API of the default
// project. A request that sets library to true is served with the library
// API of its project. Each API serves the operations with middlewares and
// options. A request that names a project or sets library, to any value,
// on an operation that does not take it gets 400 before its project is
// looked up.
func (a *API) dispatchProjects(
	swagger *openapi3.T,
	middlewares []api.StrictMiddlewareFunc,
	options api.StrictHTTPServerOptions,
) http.Handler {
	ops := newProjectOperations(swagger)
	build := func(target *API) http.Handler {
		scoped := append(slices.Clone(middlewares), target.projectScopeMiddleware(ops))
		return api.Handler(api.NewStrictHandlerWithOptions(target, scoped, options))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes := a.projectRoutes(build)
		query := r.URL.Query()
		name, named, err := singleValue(query, projectParam)
		library, libraryNamed := false, false
		if err == nil {
			library, libraryNamed, err = libraryRequested(query)
		}
		if err == nil && libraryNamed {
			err = ops.refusal(routes, r, libraryParam, ops.library)
		}
		if err == nil && named {
			err = ops.refusal(routes, r, projectParam, ops.takes)
		}
		if err == nil && library && a.config.Paths.AltDAGsDir == "" {
			err = errNoLibrary
		}
		if err != nil {
			a.handleError(w, r, err)
			return
		}
		if !named && !library {
			routes.ServeHTTP(w, r)
			return
		}
		if !named {
			name = project.DefaultName
		}
		access, err := a.projectAccessFor(r.Context(), name)
		if err != nil {
			a.handleError(w, r, err)
			return
		}
		lookup := a.projectAPIs
		if library {
			lookup = a.libraryAPIs
		}
		target, ok := lookup(access.Project)
		if !ok {
			a.handleError(w, r, projectUnserved(access.Project, name))
			return
		}
		ctx := withProjectScope(r.Context(), access)
		if library {
			ctx = context.WithValue(ctx, libraryScopeKey{}, true)
		}
		target.projectRoutes(build).ServeHTTP(w, r.WithContext(ctx))
	})
}

// projectScopeMiddleware gives an operation that takes project the caller's
// access to the default project when the request names none, and names the
// project in the audit entries the operation logs. A search that names no
// project reads every project the caller can see, so it gets no default
// access.
func (a *API) projectScopeMiddleware(ops projectOperations) api.StrictMiddlewareFunc {
	return func(next api.StrictHandlerFunc, operationID string) api.StrictHandlerFunc {
		if !ops.takes[operationID] {
			return next
		}
		dagParam := "fileName"
		if ops.runs[operationID] {
			dagParam = "name"
		}
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			scope, ok := projectScopeFrom(ctx)
			if !ok && searchesProjects[operationID] {
				return next(context.WithValue(ctx, allProjectsSearchKey{}, true), w, r, request)
			}
			if !ok {
				access, err := a.projectAccessFor(ctx, project.DefaultName)
				if err != nil {
					return nil, err
				}
				scope, ctx = access, withProjectScope(ctx, access)
			}
			ctx = withAuditProject(ctx, scope.Project)
			response, err := next(ctx, w, r, request)
			return response, a.dagNotFoundInProject(ctx, chi.URLParam(r, dagParam), err)
		}
	}
}

// projectAccessFor returns the caller's access to the project called name.
func (a *API) projectAccessFor(ctx context.Context, name string) (projectaccess.Access, error) {
	user, err := a.projectCaller(ctx)
	if err != nil {
		return projectaccess.Access{}, err
	}
	access, err := a.projectRequests.Get(ctx, user, name)
	if errors.Is(err, project.ErrNotFound) {
		return projectaccess.Access{}, projectNotFound(name)
	}
	return access, err
}

// projectCaller returns the user whose projects a request reaches: the
// caller when roles apply to it, and otherwise an admin.
func (a *API) projectCaller(ctx context.Context) (*auth.User, error) {
	if !a.rolesApply(ctx) {
		return &auth.User{Role: auth.RoleAdmin}, nil
	}
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		return nil, errAuthRequired
	}
	return user, nil
}

// projectUnserved is the error for a request to p, named name, whose API
// cannot be served. A project being deleted is not found. Any other project
// is registered but its stores or API have not opened, so the request may
// succeed later.
func projectUnserved(p project.Project, name string) *Error {
	if p.Deleting {
		return projectNotFound(name)
	}
	return &Error{
		HTTPStatus: http.StatusServiceUnavailable,
		Code:       api.ErrorCodeInternalError,
		Message:    fmt.Sprintf("project %q is unavailable: its stores are not open yet; retry in a few seconds, and see the server log if this persists", name),
	}
}

func projectNotFound(name string) *Error {
	return &Error{
		HTTPStatus: http.StatusNotFound,
		Code:       api.ErrorCodeNotFound,
		Message:    fmt.Sprintf("project %q not found", name),
	}
}

// dagNotFoundInProject returns err, or, when err answers 404 for the DAG
// called name and the addressed project has no such DAG, an error that
// names the projects the caller can see that have one.
func (a *API) dagNotFoundInProject(ctx context.Context, name string, err error) error {
	if err == nil || name == "" || inLibraryScope(ctx) {
		return err
	}
	if _, _, status := a.resolveError(err); status != http.StatusNotFound {
		return err
	}
	scope, ok := projectScopeFrom(ctx)
	if !ok || hasDAG(ctx, a.dagRepository, name) {
		return err
	}
	user, callerErr := a.projectCaller(ctx)
	if callerErr != nil {
		return err
	}
	visible, listErr := a.projectRequests.List(ctx, user)
	if listErr != nil {
		return err
	}
	var others []string
	for _, access := range visible {
		if access.Project.ID == scope.Project.ID {
			continue
		}
		if dags, ok := a.projectDAGs(access.Project); ok && hasDAG(ctx, dags, name) {
			others = append(others, access.Project.Name)
		}
	}
	notFound := &Error{
		HTTPStatus: http.StatusNotFound,
		Code:       api.ErrorCodeNotFound,
		Message:    project.DAGNotFoundMessage(name, scope.Project.Name, others),
	}
	if len(others) > 0 {
		notFound.Details = map[string]any{"projects": others}
	}
	return notFound
}

// errProjectSettingsUnreadable is what a check of checkProjects returns when
// a project's settings it needs did not open.
var errProjectSettingsUnreadable = errors.New("the project's settings cannot be read")

// checkProjects calls check with the API of each registered project while
// projects are on, the default project's included, under strict reads. It
// returns the first error that wraps inUse, naming its project. Any other
// failure, as a record or a project's settings that cannot be read, fails
// the check with 503 naming the project, since the check cannot tell that
// the project does not use what it checks. A project being deleted counts,
// since a refused delete keeps its settings.
func (a *API) checkProjects(ctx context.Context, inUse error, check func(context.Context, *API) error) error {
	if a.projectRequests == nil || a.projectAPIs == nil {
		return nil
	}
	ctx = persis.WithStrictReads(ctx)
	// Every project counts, whatever the caller's role in it.
	projects, err := a.projectRequests.List(ctx, &auth.User{Role: auth.RoleAdmin})
	if err != nil {
		return err
	}
	for _, access := range projects {
		p := access.Project
		target, ok := a, true
		if !strings.EqualFold(p.Name, project.DefaultName) {
			target, ok = a.projectAPIs(p)
		}
		err := errProjectSettingsUnreadable
		if ok {
			err = check(ctx, target)
		}
		switch {
		case err == nil:
		case errors.Is(err, inUse):
			return fmt.Errorf("project %s: %w", p.Name, err)
		default:
			logger.Warn(ctx, "Failed to check a project's settings", tag.Name(p.Name), tag.Error(err))
			return &Error{
				HTTPStatus: http.StatusServiceUnavailable,
				Code:       api.ErrorCodeInternalError,
				Message:    fmt.Sprintf("project %s: its settings cannot be read", p.Name),
			}
		}
	}
	return nil
}

// hasDAG reports whether dags has a DAG called name. A DAG that cannot be
// read counts, since its file exists.
func hasDAG(ctx context.Context, dags *persis.DAGRepository, name string) bool {
	_, err := dags.GetMetadata(ctx, name)
	return !errors.Is(err, os.ErrNotExist) && !errors.Is(err, persis.ErrDAGNotFound)
}

// inOtherProject reports whether the API serves a project other than the
// default one.
func (a *API) inOtherProject() bool {
	name := a.dagRunMgr.Project()
	return name != "" && !strings.EqualFold(name, project.DefaultName)
}

// dagWebhookStore holds the webhooks of the DAGs of one project, by DAG
// name.
type dagWebhookStore interface {
	GetByDAGName(ctx context.Context, dagName string) (*auth.Webhook, error)
	DeleteByDAGName(ctx context.Context, dagName string) error
	RenameDAG(ctx context.Context, oldName, newName string) error
}

// dagWebhooks returns the webhooks of the API's project, or nil when the
// project keeps none. The default project's are the auth service's; another
// project's are in its own store.
func (a *API) dagWebhooks(ctx context.Context) (dagWebhookStore, error) {
	if !a.inOtherProject() {
		if a.authService == nil || !a.authService.HasWebhookStore() {
			return nil, nil
		}
		return serviceWebhooks{a.authService}, nil
	}
	if a.webhookProjects == nil {
		return nil, nil
	}
	target, err := a.webhookProjects.Get(ctx, a.dagRunMgr.Project())
	if err != nil {
		return nil, fmt.Errorf("open the webhooks of project %s: %w", a.dagRunMgr.Project(), err)
	}
	if target.Webhooks == nil {
		return nil, nil
	}
	return target.Webhooks, nil
}

// webhookManager creates and changes the webhooks of one project's DAGs.
type webhookManager interface {
	CreateWebhook(ctx context.Context, dagName, creatorID string) (*authservice.CreateWebhookResult, error)
	GetWebhookByDAGName(ctx context.Context, dagName string) (*auth.Webhook, error)
	ListWebhooks(ctx context.Context) ([]*auth.Webhook, error)
	DeleteWebhook(ctx context.Context, dagName string) error
	RegenerateWebhookToken(ctx context.Context, dagName string) (*authservice.CreateWebhookResult, error)
	ToggleWebhook(ctx context.Context, dagName string, enabled bool) (*auth.Webhook, error)
	ConfigureWebhookProfiles(ctx context.Context, dagName string, allowedProfiles []string) (*auth.Webhook, error)
	CreateWebhookProfileToken(ctx context.Context, dagName, name, profile, creatorID string) (*authservice.CreateWebhookResult, error)
	RevokeWebhookProfileToken(ctx context.Context, dagName, tokenID string) (*auth.Webhook, error)
	EnableWebhookHMAC(ctx context.Context, dagName string, authMode auth.WebhookAuthMode, enforcementMode auth.WebhookHMACEnforcementMode) (*authservice.WebhookHMACSecretResult, error)
	ConfigureWebhookHMAC(ctx context.Context, dagName string, authMode auth.WebhookAuthMode, enforcementMode auth.WebhookHMACEnforcementMode) (*auth.Webhook, error)
	RegenerateWebhookHMACSecret(ctx context.Context, dagName string) (*authservice.WebhookHMACSecretResult, error)
	DisableWebhookHMAC(ctx context.Context, dagName string) (*auth.Webhook, error)
	EnablePublicWebhook(ctx context.Context, dagName string) (*auth.Webhook, error)
	DisablePublicWebhook(ctx context.Context, dagName string) (*auth.Webhook, error)
	RegeneratePublicWebhookToken(ctx context.Context, dagName string) (*auth.Webhook, error)
	ConfigurePublicWebhookSender(ctx context.Context, dagName string, input authservice.PublicWebhookSenderInput) (*authservice.PublicWebhookSenderResult, error)
}

// webhookManagement checks that the caller may manage webhooks and returns
// the manager of the webhooks of the API's project.
func (a *API) webhookManagement(ctx context.Context) (webhookManager, error) {
	if err := a.requireWebhookManagement(ctx); err != nil {
		return nil, err
	}
	if !a.inOtherProject() {
		return a.authService, nil
	}
	webhooks, err := a.dagWebhooks(ctx)
	if err != nil {
		return nil, err
	}
	store, ok := webhooks.(auth.WebhookStore)
	if !ok {
		return nil, errWebhookManagementDisabled
	}
	// The service is used only for the webhooks of store, which it hashes
	// and encrypts as the server's auth service does.
	return authservice.New(nil, authservice.Config{}, authservice.WithWebhookStore(store)), nil
}

// serviceWebhooks reaches the webhooks that the auth service keeps.
type serviceWebhooks struct {
	service AuthService
}

func (s serviceWebhooks) GetByDAGName(ctx context.Context, dagName string) (*auth.Webhook, error) {
	return s.service.GetWebhookByDAGName(ctx, dagName)
}

func (s serviceWebhooks) DeleteByDAGName(ctx context.Context, dagName string) error {
	return s.service.DeleteWebhook(ctx, dagName)
}

func (s serviceWebhooks) RenameDAG(ctx context.Context, oldName, newName string) error {
	return s.service.RenameWebhook(ctx, oldName, newName)
}

// requireDeveloperInScope requires the developer role or above: in the
// project a request addresses, and otherwise server-wide.
func (a *API) requireDeveloperInScope(ctx context.Context) error {
	return a.requireRoleInScope(ctx, auth.Role.CanWrite, a.requireDeveloperOrAbove)
}

// requireOperatorInScope requires the operator role or above: in the
// project a request addresses, and otherwise server-wide.
func (a *API) requireOperatorInScope(ctx context.Context) error {
	return a.requireRoleInScope(ctx, auth.Role.CanExecute, a.requireOperatorOrAbove)
}

// requireManagerInScope requires the manager role or above: in the project
// a request addresses, and otherwise server-wide.
func (a *API) requireManagerInScope(ctx context.Context) error {
	return a.requireRoleInScope(ctx, auth.Role.CanManageAudit, a.requireManagerOrAbove)
}

// requireProfileDefaultsRole requires the role that changes the profile
// defaults of the project a request addresses: developer or above in a
// project other than the default one, and admin otherwise.
func (a *API) requireProfileDefaultsRole(ctx context.Context) error {
	if a.inOtherProject() {
		return a.requireDeveloperInScope(ctx)
	}
	return a.requireAdmin(ctx)
}

// requireRoleInScope requires a role that allowed accepts in the project a
// request addresses, and otherwise what serverWide requires.
func (a *API) requireRoleInScope(ctx context.Context, allowed func(auth.Role) bool, serverWide func(context.Context) error) error {
	scope, ok := projectScopeFrom(ctx)
	if !ok || !a.rolesApply(ctx) {
		return serverWide(ctx)
	}
	if !allowed(scope.Role) {
		return errInsufficientPermissions
	}
	return nil
}
