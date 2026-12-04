// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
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

// projectParam is the query parameter that names the project of a request.
const projectParam = "project"

// While projects are on, a request reaches the API of the project it names:
//
//	request ──▶ dispatch: names a project?
//	              no  ──▶ default project's API; an operation that takes
//	                      project checks the caller's role there
//	              yes ──▶ that project's API, or 404 when the caller
//	                      cannot see the project
//
// Each project's API holds that project's stores, so a handler reads and
// writes only the project the request addresses.

type projectScopeKey struct{}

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
// returns the API of a registered project, the default one included, and
// dags returns its DAG store. Each reports false while the project's stores
// are not open, as while the project is being deleted.
func WithProjectAPIs(
	projects project.Registry,
	lookup func(project.Project) (*API, bool),
	dags func(project.Project) (*persis.DAGRepository, bool),
) APIOption {
	return func(a *API) {
		a.projectRequests = projectaccess.New(projects)
		a.projectAPIs = lookup
		a.projectDAGs = dags
	}
}

// projectOperations tells the operations that take project apart from the
// others.
type projectOperations struct {
	// takes holds the IDs of the operations that take project.
	takes map[string]bool
	// byRoute holds the ID of each operation by its method and path
	// template, such as "GET /dags/{fileName}".
	byRoute map[string]string
}

func newProjectOperations(swagger *openapi3.T) projectOperations {
	ops := projectOperations{takes: make(map[string]bool), byRoute: make(map[string]string)}
	for path, item := range swagger.Paths.Map() {
		for method, op := range item.Operations() {
			ops.byRoute[method+" "+path] = op.OperationID
			for _, param := range op.Parameters {
				if param.Value != nil && param.Value.In == openapi3.ParameterInQuery && param.Value.Name == projectParam {
					ops.takes[op.OperationID] = true
				}
			}
		}
	}
	return ops
}

// refusal returns the error for a request to routes that names a project
// on an operation that does not take one, and nil for any other request.
func (ops projectOperations) refusal(routes http.Handler, r *http.Request) error {
	mux, ok := routes.(chi.Routes)
	if !ok {
		return nil
	}
	path := r.URL.Path
	if rctx := chi.RouteContext(r.Context()); rctx != nil && rctx.RoutePath != "" {
		path = rctx.RoutePath
	}
	id, ok := ops.byRoute[r.Method+" "+mux.Find(chi.NewRouteContext(), r.Method, path)]
	if !ok || ops.takes[id] {
		return nil
	}
	return &Error{
		HTTPStatus: http.StatusBadRequest,
		Code:       api.ErrorCodeBadRequest,
		Message:    fmt.Sprintf("%s does not take the %s parameter", id, projectParam),
	}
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
// project. Each API serves the operations with middlewares and options.
// A request that names a project on an operation that does not take one
// gets 400 before its project is looked up.
func (a *API) dispatchProjects(
	swagger *openapi3.T,
	middlewares []api.StrictMiddlewareFunc,
	options api.StrictHTTPServerOptions,
) http.Handler {
	ops := newProjectOperations(swagger)
	build := func(target *API) http.Handler {
		scoped := append(slices.Clone(middlewares), target.projectScopeMiddleware(ops.takes))
		return api.Handler(api.NewStrictHandlerWithOptions(target, scoped, options))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes := a.projectRoutes(build)
		values, named := r.URL.Query()[projectParam]
		if !named {
			routes.ServeHTTP(w, r)
			return
		}
		if err := ops.refusal(routes, r); err != nil {
			a.handleError(w, r, err)
			return
		}
		name := ""
		if len(values) > 0 {
			name = values[0]
		}
		access, err := a.projectAccessFor(r.Context(), name)
		if err != nil {
			a.handleError(w, r, err)
			return
		}
		target, ok := a.projectAPIs(access.Project)
		if !ok {
			a.handleError(w, r, projectUnserved(access.Project, name))
			return
		}
		target.projectRoutes(build).ServeHTTP(w, r.WithContext(withProjectScope(r.Context(), access)))
	})
}

// projectScopeMiddleware gives an operation that takes project the caller's
// access to the default project when the request names none, and names the
// project in the audit entries the operation logs.
func (a *API) projectScopeMiddleware(takes map[string]bool) api.StrictMiddlewareFunc {
	return func(next api.StrictHandlerFunc, operationID string) api.StrictHandlerFunc {
		if !takes[operationID] {
			return next
		}
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			scope, ok := projectScopeFrom(ctx)
			if !ok {
				access, err := a.projectAccessFor(ctx, project.DefaultName)
				if err != nil {
					return nil, err
				}
				scope, ctx = access, withProjectScope(ctx, access)
			}
			ctx = withAuditProject(ctx, scope.Project)
			response, err := next(ctx, w, r, request)
			return response, a.dagNotFoundInProject(ctx, chi.URLParam(r, "fileName"), err)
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
		Message:    fmt.Sprintf("project %q is unavailable: its stores are not open", name),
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
	if err == nil || name == "" {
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
	message := fmt.Sprintf("DAG %s not found in project %s", name, scope.Project.Name)
	if len(others) > 0 {
		message += "; projects with a DAG of that name: " + strings.Join(others, ", ")
	}
	return &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: message}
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
