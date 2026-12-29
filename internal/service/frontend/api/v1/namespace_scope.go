// Copyright The Dagu Authors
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
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
	"github.com/dagucloud/dagu/v2/internal/service/namespaceaccess"
	"github.com/getkin/kin-openapi/openapi3"
	"github.com/go-chi/chi/v5"
)

const (
	// namespaceParam is the query parameter that names the namespace of a
	// request.
	namespaceParam = "namespace"
	// legacyNamespaceParam named the namespace of a request in releases with
	// projects. The server reads it as namespace, and sends it with namespace
	// to remote nodes, which may run such a release.
	legacyNamespaceParam = "project"
	// libraryParam is the query parameter that, set to true, addresses the
	// library DAGs that run in the namespace of a request.
	libraryParam = "library"
)

// While namespaces are on, a request reaches the API of the namespace it names:
//
//	request ──▶ dispatch: names a namespace?
//	              no  ──▶ default namespace's API; an operation that takes
//	                      namespace checks the caller's role there
//	              yes ──▶ that namespace's API, or 404 when the caller
//	                      cannot see the namespace
//	            library=true ──▶ the namespace's library API instead
//
// Each namespace's API holds that namespace's stores, so a handler reads and
// writes only the namespace the request addresses. A namespace's library API
// holds the library's DAGs and the runs of library DAGs in the namespace.

type (
	namespaceScopeKey struct{}
	libraryScopeKey   struct{}
)

// inLibraryScope reports whether a request addresses the library DAGs of
// its namespace.
func inLibraryScope(ctx context.Context) bool {
	library, _ := ctx.Value(libraryScopeKey{}).(bool)
	return library
}

// withNamespaceScope returns ctx carrying the namespace a request addresses and
// the caller's role in it.
func withNamespaceScope(ctx context.Context, access namespaceaccess.Access) context.Context {
	return context.WithValue(ctx, namespaceScopeKey{}, access)
}

// namespaceScopeFrom returns the namespace a request addresses, when it names
// one or its operation takes namespace.
func namespaceScopeFrom(ctx context.Context) (namespaceaccess.Access, bool) {
	access, ok := ctx.Value(namespaceScopeKey{}).(namespaceaccess.Access)
	return access, ok
}

// WithNamespaceAPIs sets what serves the DAGs and runs of each namespace while
// namespaces are on. namespaces holds the namespaces a request may name. lookup
// returns the API of a registered namespace, the default one included, dags
// returns its DAG store, and library returns the API of the library DAGs
// that run in it. Each reports false while the namespace's stores are not
// open, as while the namespace is being deleted.
func WithNamespaceAPIs(
	namespaces namespace.Registry,
	lookup func(namespace.Namespace) (*API, bool),
	dags func(namespace.Namespace) (*persis.DAGRepository, bool),
	library func(namespace.Namespace) (*API, bool),
) APIOption {
	return func(a *API) {
		a.namespaceRequests = namespaceaccess.New(namespaces)
		a.namespaceAPIs = lookup
		a.namespaceDAGs = dags
		a.libraryAPIs = library
	}
}

// namespaceOperations tells the operations that take namespace apart from the
// others.
type namespaceOperations struct {
	// takes holds the IDs of the operations that take namespace.
	takes map[string]bool
	// library holds the IDs of the operations that take library.
	library map[string]bool
	// byRoute holds the ID of each operation by its method and path
	// template, such as "GET /dags/{fileName}".
	byRoute map[string]string
}

func newNamespaceOperations(swagger *openapi3.T) namespaceOperations {
	ops := namespaceOperations{
		takes:   make(map[string]bool),
		library: make(map[string]bool),
		byRoute: make(map[string]string),
	}
	for path, item := range swagger.Paths.Map() {
		for method, op := range item.Operations() {
			ops.byRoute[method+" "+path] = op.OperationID
			for _, param := range op.Parameters {
				if param.Value == nil || param.Value.In != openapi3.ParameterInQuery {
					continue
				}
				switch param.Value.Name {
				case namespaceParam:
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
func (ops namespaceOperations) refusal(routes http.Handler, r *http.Request, param string, takes map[string]bool) error {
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
	hint := "this path serves no single namespace; remove namespace"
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

// namespaceRoutes returns the handler of the API's routes, built once by
// build.
func (a *API) namespaceRoutes(build func(*API) http.Handler) http.Handler {
	a.routesOnce.Do(func() {
		a.routes = build(a)
	})
	return a.routes
}

// dispatchNamespaces serves a request that names a namespace with that
// namespace's API, and any other request with the API of the default
// namespace. A request that sets library to true is served with the library
// API of its namespace. Each API serves the operations with middlewares and
// options. A request that names a namespace or sets library, to any value,
// on an operation that does not take it gets 400 before its namespace is
// looked up.
func (a *API) dispatchNamespaces(
	swagger *openapi3.T,
	middlewares []api.StrictMiddlewareFunc,
	options api.StrictHTTPServerOptions,
) http.Handler {
	ops := newNamespaceOperations(swagger)
	build := func(target *API) http.Handler {
		scoped := append(slices.Clone(middlewares), target.namespaceScopeMiddleware(ops.takes))
		return api.Handler(api.NewStrictHandlerWithOptions(target, scoped, options))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes := a.namespaceRoutes(build)
		query := r.URL.Query()
		name, named, err := singleValue(query, namespaceParam)
		library, libraryNamed := false, false
		if err == nil {
			library, libraryNamed, err = libraryRequested(query)
		}
		if err == nil && libraryNamed {
			err = ops.refusal(routes, r, libraryParam, ops.library)
		}
		if err == nil && named {
			err = ops.refusal(routes, r, namespaceParam, ops.takes)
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
			name = namespace.DefaultName
		}
		access, err := a.namespaceAccessFor(r.Context(), name)
		if err != nil {
			a.handleError(w, r, err)
			return
		}
		lookup := a.namespaceAPIs
		if library {
			lookup = a.libraryAPIs
		}
		target, ok := lookup(access.Namespace)
		if !ok {
			a.handleError(w, r, namespaceUnserved(access.Namespace, name))
			return
		}
		ctx := withNamespaceScope(r.Context(), access)
		if library {
			ctx = context.WithValue(ctx, libraryScopeKey{}, true)
		}
		target.namespaceRoutes(build).ServeHTTP(w, r.WithContext(ctx))
	})
}

// namespaceScopeMiddleware gives an operation that takes namespace the caller's
// access to the default namespace when the request names none, and names the
// namespace in the audit entries the operation logs. A search that names no
// namespace reads every namespace the caller can see, so it gets no default
// access.
func (a *API) namespaceScopeMiddleware(takes map[string]bool) api.StrictMiddlewareFunc {
	return func(next api.StrictHandlerFunc, operationID string) api.StrictHandlerFunc {
		if !takes[operationID] {
			return next
		}
		return func(ctx context.Context, w http.ResponseWriter, r *http.Request, request any) (any, error) {
			scope, ok := namespaceScopeFrom(ctx)
			if !ok && searchesNamespaces[operationID] {
				return next(context.WithValue(ctx, allNamespacesSearchKey{}, true), w, r, request)
			}
			if !ok {
				access, err := a.namespaceAccessFor(ctx, namespace.DefaultName)
				if err != nil {
					return nil, err
				}
				scope, ctx = access, withNamespaceScope(ctx, access)
			}
			ctx = withAuditNamespace(ctx, scope.Namespace)
			response, err := next(ctx, w, r, request)
			return response, a.dagNotFoundInNamespace(ctx, chi.URLParam(r, "fileName"), err)
		}
	}
}

// namespaceAccessFor returns the caller's access to the namespace called name.
func (a *API) namespaceAccessFor(ctx context.Context, name string) (namespaceaccess.Access, error) {
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return namespaceaccess.Access{}, err
	}
	access, err := a.namespaceRequests.Get(ctx, user, name)
	if errors.Is(err, namespace.ErrNotFound) {
		return namespaceaccess.Access{}, namespaceNotFound(name)
	}
	return access, err
}

// namespaceCaller returns the user whose namespaces a request reaches: the
// caller when roles apply to it, and otherwise an admin. callerNamespaces
// lists those namespaces.
func (a *API) namespaceCaller(ctx context.Context) (*auth.User, error) {
	if !a.rolesApply(ctx) {
		return &auth.User{Role: auth.RoleAdmin}, nil
	}
	user, ok := auth.UserFromContext(ctx)
	if !ok {
		return nil, errAuthRequired
	}
	return user, nil
}

// callerNamespaces returns the namespaces that the caller of ctx can see,
// with its role in each, ordered by name. Under external authorization, a
// request that the PDP was asked about on one namespace sees that namespace
// alone.
func (a *API) callerNamespaces(ctx context.Context) ([]namespaceaccess.Access, error) {
	if asked, ok := a.askedNamespace(ctx); ok {
		return []namespaceaccess.Access{asked}, nil
	}
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return nil, err
	}
	return a.namespaceRequests.List(ctx, user)
}

// namespaceUnserved is the error for a request to p, named name, whose API
// cannot be served. A namespace being deleted is not found. Any other namespace
// is registered but its stores or API have not opened, so the request may
// succeed later.
func namespaceUnserved(p namespace.Namespace, name string) *Error {
	if p.Deleting {
		return namespaceNotFound(name)
	}
	return &Error{
		HTTPStatus: http.StatusServiceUnavailable,
		Code:       api.ErrorCodeInternalError,
		Message:    fmt.Sprintf("namespace %q is unavailable: its stores are not open yet; retry in a few seconds, and see the server log if this persists", name),
	}
}

func namespaceNotFound(name string) *Error {
	return &Error{
		HTTPStatus: http.StatusNotFound,
		Code:       api.ErrorCodeNotFound,
		Message:    fmt.Sprintf("namespace %q not found", name),
	}
}

// dagNotFoundInNamespace returns err, or, when err answers 404 for the DAG
// called name and the addressed namespace has no such DAG, an error that
// names the namespaces the caller can see that have one.
func (a *API) dagNotFoundInNamespace(ctx context.Context, name string, err error) error {
	return a.dagNotFoundInNamespaceBy(ctx, name, err, hasDAG)
}

// dagNotFoundInNamespaceBy is dagNotFoundInNamespace that asks has whether a
// namespace's DAGs hold the DAG called name.
func (a *API) dagNotFoundInNamespaceBy(ctx context.Context, name string, err error, has func(context.Context, *persis.DAGRepository, string) bool) error {
	if err == nil || name == "" || inLibraryScope(ctx) {
		return err
	}
	if _, _, status := a.resolveError(err); status != http.StatusNotFound {
		return err
	}
	scope, ok := namespaceScopeFrom(ctx)
	if !ok || has(ctx, a.dagRepository, name) {
		return err
	}
	visible, listErr := a.callerNamespaces(ctx)
	if listErr != nil {
		return err
	}
	var others []string
	for _, access := range visible {
		if access.Namespace.ID == scope.Namespace.ID {
			continue
		}
		if dags, ok := a.namespaceDAGs(access.Namespace); ok && has(ctx, dags, name) {
			others = append(others, access.Namespace.Name)
		}
	}
	notFound := &Error{
		HTTPStatus: http.StatusNotFound,
		Code:       api.ErrorCodeNotFound,
		Message:    namespace.DAGNotFoundMessage(name, scope.Namespace.Name, others),
	}
	if len(others) > 0 {
		notFound.Details = map[string]any{"namespaces": others}
	}
	return notFound
}

// errNamespaceSettingsUnreadable is what a check of checkNamespaces returns when
// a namespace's settings it needs did not open.
var errNamespaceSettingsUnreadable = errors.New("the namespace's settings cannot be read")

// checkNamespaces calls check with the API of each registered namespace while
// namespaces are on, the default namespace's included, under strict reads. It
// returns the first error that wraps inUse, naming its namespace. Any other
// failure, as a record or a namespace's settings that cannot be read, fails
// the check with 503 naming the namespace, since the check cannot tell that
// the namespace does not use what it checks. A namespace being deleted counts,
// since a refused delete keeps its settings.
func (a *API) checkNamespaces(ctx context.Context, inUse error, check func(context.Context, *API) error) error {
	if a.namespaceRequests == nil || a.namespaceAPIs == nil {
		return nil
	}
	ctx = persis.WithStrictReads(ctx)
	// Every namespace counts, whatever the caller's role in it.
	namespaces, err := a.namespaceRequests.List(ctx, &auth.User{Role: auth.RoleAdmin})
	if err != nil {
		return err
	}
	for _, access := range namespaces {
		p := access.Namespace
		target, ok := a, true
		if !strings.EqualFold(p.Name, namespace.DefaultName) {
			target, ok = a.namespaceAPIs(p)
		}
		err := errNamespaceSettingsUnreadable
		if ok {
			err = check(ctx, target)
		}
		switch {
		case err == nil:
		case errors.Is(err, inUse):
			return fmt.Errorf("namespace %s: %w", p.Name, err)
		default:
			logger.Warn(ctx, "Failed to check a namespace's settings", tag.Name(p.Name), tag.Error(err))
			return &Error{
				HTTPStatus: http.StatusServiceUnavailable,
				Code:       api.ErrorCodeInternalError,
				Message:    fmt.Sprintf("namespace %s: its settings cannot be read", p.Name),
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

// inOtherNamespace reports whether the API serves a namespace other than the
// default one.
func (a *API) inOtherNamespace() bool {
	name := a.dagRunMgr.Namespace()
	return name != "" && !strings.EqualFold(name, namespace.DefaultName)
}

// dagWebhookStore holds the webhooks of the DAGs of one namespace, by DAG
// name.
type dagWebhookStore interface {
	GetByDAGName(ctx context.Context, dagName string) (*auth.Webhook, error)
	DeleteByDAGName(ctx context.Context, dagName string) error
}

// dagWebhooks returns the webhooks of the API's namespace, or nil when the
// namespace keeps none. The default namespace's are the auth service's; another
// namespace's are in its own store.
func (a *API) dagWebhooks(ctx context.Context) (dagWebhookStore, error) {
	if !a.inOtherNamespace() {
		if a.authService == nil || !a.authService.HasWebhookStore() {
			return nil, nil
		}
		return serviceWebhooks{a.authService}, nil
	}
	if a.webhookNamespaces == nil {
		return nil, nil
	}
	target, err := a.webhookNamespaces.Get(ctx, a.dagRunMgr.Namespace())
	if err != nil {
		return nil, fmt.Errorf("open the webhooks of namespace %s: %w", a.dagRunMgr.Namespace(), err)
	}
	if target.Webhooks == nil {
		return nil, nil
	}
	return target.Webhooks, nil
}

// webhookManager creates and changes the webhooks of one namespace's DAGs.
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
// the manager of the webhooks of the API's namespace.
func (a *API) webhookManagement(ctx context.Context) (webhookManager, error) {
	if err := a.requireWebhookManagement(ctx); err != nil {
		return nil, err
	}
	if !a.inOtherNamespace() {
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

// requireDeveloperInScope requires the developer role or above: in the
// namespace a request addresses, and otherwise server-wide.
func (a *API) requireDeveloperInScope(ctx context.Context) error {
	return a.requireRoleInScope(ctx, auth.Role.CanWrite, a.requireDeveloperOrAbove)
}

// requireOperatorInScope requires the operator role or above: in the
// namespace a request addresses, and otherwise server-wide.
func (a *API) requireOperatorInScope(ctx context.Context) error {
	return a.requireRoleInScope(ctx, auth.Role.CanExecute, a.requireOperatorOrAbove)
}

// requireManagerInScope requires the manager role or above: in the namespace
// a request addresses, and otherwise server-wide.
func (a *API) requireManagerInScope(ctx context.Context) error {
	return a.requireRoleInScope(ctx, auth.Role.CanManageAudit, a.requireManagerOrAbove)
}

// requireProfileDefaultsRole requires the role that changes the profile
// defaults of the namespace a request addresses: developer or above in a
// namespace other than the default one, and admin otherwise.
func (a *API) requireProfileDefaultsRole(ctx context.Context) error {
	if a.inOtherNamespace() {
		return a.requireDeveloperInScope(ctx)
	}
	return a.requireAdmin(ctx)
}

// requireRoleInScope requires a role that allowed accepts in the namespace a
// request addresses, and otherwise what serverWide requires.
func (a *API) requireRoleInScope(ctx context.Context, allowed func(auth.Role) bool, serverWide func(context.Context) error) error {
	scope, ok := namespaceScopeFrom(ctx)
	if !ok || !a.rolesApply(ctx) {
		return serverWide(ctx)
	}
	if !allowed(scope.Role) {
		return errInsufficientPermissions
	}
	return nil
}
