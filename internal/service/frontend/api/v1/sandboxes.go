// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
)

// SandboxHost manages the named sandboxes of the host that the server runs
// on (Spec 117, "UI and REST API").
type SandboxHost interface {
	// List returns the sandboxes of every namespace.
	List(ctx context.Context) ([]owner.Info, error)
	// Stop stops a sandbox and keeps its files. It returns an error that
	// wraps owner.ErrInUse or owner.ErrNotFound when it cannot.
	Stop(ctx context.Context, ns owner.Namespace, name string) error
	// Delete deletes a sandbox and its files. It returns an error that
	// wraps owner.ErrInUse or owner.ErrNotFound when it cannot.
	Delete(ctx context.Context, ns owner.Namespace, name string) error
	// Check returns nil when the host can run a sandbox, a
	// *sandbox.HostError that says what it lacks, or another error when
	// the check failed.
	Check(ctx context.Context) error
}

// sandboxesPath is the first segment of the paths of the sandbox endpoints.
const sandboxesPath = "sandboxes"

// WithSandboxHost sets the host whose sandboxes the API serves. Without
// it, or while experimental_sandbox is off, the API answers no sandbox
// endpoint.
func WithSandboxHost(host SandboxHost) APIOption {
	return func(a *API) {
		a.sandboxes = host
	}
}

// sandboxesOn reports whether the API serves the sandbox endpoints.
func (a *API) sandboxesOn() bool {
	return a.sandboxes != nil && a.config.SandboxEnabled
}

// isSandboxPath reports whether path, under mountedAPIPath, is that of a
// sandbox endpoint.
func isSandboxPath(path, mountedAPIPath string) bool {
	relative, ok := strings.CutPrefix(path, strings.TrimSuffix(mountedAPIPath, "/"))
	if !ok {
		return false
	}
	root, _, _ := strings.Cut(strings.TrimPrefix(relative, "/"), "/")
	return root == sandboxesPath
}

// hideSandboxRoutes answers every sandbox endpoint as the router answers a
// path it does not serve.
func hideSandboxRoutes(mountedAPIPath string) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if isSandboxPath(r.URL.Path, mountedAPIPath) {
				http.NotFound(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// ListSandboxes lists the sandboxes of the namespaces whose DAGs the caller
// can see, and of those that no longer exist to a caller who can see the
// DAGs of every namespace.
func (a *API) ListSandboxes(ctx context.Context, _ api.ListSandboxesRequestObject) (api.ListSandboxesResponseObject, error) {
	// Sandboxes are read before namespaces, so that the sandbox of a
	// namespace created meanwhile is not taken for one of a deleted one.
	infos, err := a.sandboxes.List(ctx)
	if err != nil {
		return nil, err
	}
	visible, every, err := a.sandboxNamespaces(ctx)
	if err != nil {
		return nil, err
	}
	list := make([]api.Sandbox, 0, len(infos))
	for _, info := range infos {
		var deletedID *string
		switch {
		case visible == nil:
			// While namespaces are off, every run is in the default
			// namespace.
			if info.Namespace.ID != "" {
				continue
			}
			if info.Uses, err = a.visibleSandboxUses(ctx, info.Uses); err != nil {
				return nil, err
			}
		case visible[info.Namespace.ID]:
			// The caller sees every run of a namespace that it sees.
		case every.IsSet():
			// The namespace no longer exists: a caller who sees every
			// namespace sees each one that exists.
			deletedID = &info.Namespace.ID
		default:
			continue
		}
		sandbox := toSandbox(info)
		sandbox.DeletedNamespaceId = deletedID
		list = append(list, sandbox)
	}
	slices.SortFunc(list, func(x, y api.Sandbox) int {
		return cmp.Or(cmp.Compare(x.Namespace, y.Namespace),
			cmp.Compare(valueOf(x.DeletedNamespaceId), valueOf(y.DeletedNamespaceId)),
			cmp.Compare(x.Name, y.Name))
	})
	return api.ListSandboxes200JSONResponse{Sandboxes: list}, nil
}

// sandboxNamespaces returns the IDs of the namespaces whose DAGs the caller
// can see, as owner.Namespace has them, or nil while namespaces are off,
// when every run is in the default namespace. every is the role of the
// caller in every namespace, which is not set for a caller limited to some.
func (a *API) sandboxNamespaces(ctx context.Context) (visible map[string]bool, every auth.Role, err error) {
	if !a.NamespacesEnabled() {
		return nil, auth.RoleNone, nil
	}
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return nil, auth.RoleNone, err
	}
	access, err := a.namespaceRequests.List(ctx, user)
	if err != nil {
		return nil, auth.RoleNone, err
	}
	visible = make(map[string]bool, len(access))
	for _, p := range access {
		visible[owner.NamespaceOf(p.Namespace).ID] = true
	}
	return visible, auth.ServerRole(user.Role, user.WorkspaceAccess), nil
}

// visibleSandboxUses returns the uses whose runs the caller can see while
// namespaces are off: those in the workspaces of its access. It reads the
// run of a use only for a caller limited to some workspaces.
func (a *API) visibleSandboxUses(ctx context.Context, uses []owner.Use) ([]owner.Use, error) {
	if len(uses) == 0 || a.workspaceFilterForContext(ctx) == nil {
		return uses, nil
	}
	visible := make([]owner.Use, 0, len(uses))
	for _, use := range uses {
		workspaceName, err := a.workspaceNameForDAGRun(ctx, use.Run)
		switch {
		case errors.Is(err, dagrun.ErrDAGRunIDNotFound):
			// The run ended and was removed since the sandbox listed it.
			continue
		case err != nil:
			return nil, fmt.Errorf("find the workspace of the run %s: %w", use.Run, err)
		}
		if a.canAccessWorkspace(ctx, workspaceName) {
			visible = append(visible, use)
		}
	}
	return visible, nil
}

func toSandbox(info owner.Info) api.Sandbox {
	s := api.Sandbox{
		Namespace: info.Namespace.Name,
		Name:      info.Name,
		State:     api.SandboxStateStopped,
		Image:     info.Image,
		Digest:    info.Digest.String(),
		Size:      info.Size,
		Kept:      info.Kept,
		Uses:      make([]api.SandboxUse, 0, len(info.Uses)),
	}
	if info.State == owner.StateRunning {
		s.State = api.SandboxStateRunning
	}
	if !info.LastUsed.IsZero() {
		s.LastUsed = &info.LastUsed
	}
	for _, use := range info.Uses {
		s.Uses = append(s.Uses, api.SandboxUse{
			DagName:    use.DAG,
			DagRunName: use.Run.Name,
			DagRunId:   use.Run.ID,
			StepName:   use.Step,
		})
	}
	return s
}

// CheckSandboxHost says what the host lacks to run a sandbox, to a caller
// who can see the DAGs of a namespace.
func (a *API) CheckSandboxHost(ctx context.Context, _ api.CheckSandboxHostRequestObject) (api.CheckSandboxHostResponseObject, error) {
	visible, _, err := a.sandboxNamespaces(ctx)
	if err != nil {
		return nil, err
	}
	if a.NamespacesEnabled() && len(visible) == 0 {
		return nil, errInsufficientPermissions
	}
	missing := []api.SandboxHostNeed{}
	err = a.sandboxes.Check(ctx)
	var hostErr *sandbox.HostError
	switch {
	case err == nil:
	case errors.As(err, &hostErr):
		for _, need := range hostErr.Missing {
			n := api.SandboxHostNeed{What: need.What}
			if need.Fix != "" {
				n.Fix = &need.Fix
			}
			missing = append(missing, n)
		}
	default:
		return nil, &Error{
			HTTPStatus: http.StatusInternalServerError,
			Code:       api.ErrorCodeInternalError,
			Message:    "Dagu could not check the host: " + err.Error(),
		}
	}
	return api.CheckSandboxHost200JSONResponse{Missing: missing}, nil
}

// StopSandbox stops a sandbox and keeps its files.
func (a *API) StopSandbox(ctx context.Context, request api.StopSandboxRequestObject) (api.StopSandboxResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	ctx, ns, err := a.sandboxAccess(ctx, request.Namespace, request.Name, auth.Role.CanExecute, a.requireOperatorOrAbove)
	if err != nil {
		return nil, err
	}
	if sandbox.CheckName(request.Name) != nil {
		return nil, sandboxError(request.Name, owner.ErrNotFound)
	}
	if err := a.sandboxes.Stop(ctx, ns, request.Name); err != nil {
		return nil, sandboxError(request.Name, err)
	}
	a.logAudit(ctx, audit.CategorySandbox, "sandbox_stop", map[string]any{"sandbox": request.Name})
	return api.StopSandbox204Response{}, nil
}

// DeleteSandbox deletes a sandbox and its files.
func (a *API) DeleteSandbox(ctx context.Context, request api.DeleteSandboxRequestObject) (api.DeleteSandboxResponseObject, error) {
	ctx, ns, err := a.sandboxAccess(ctx, request.Namespace, request.Name, auth.Role.IsAdmin, a.requireAdmin)
	if err != nil {
		return nil, err
	}
	if sandbox.CheckName(request.Name) != nil {
		return nil, sandboxError(request.Name, owner.ErrNotFound)
	}
	if err := a.sandboxes.Delete(ctx, ns, request.Name); err != nil {
		return nil, sandboxError(request.Name, err)
	}
	a.logAudit(ctx, audit.CategorySandbox, "sandbox_delete", map[string]any{"sandbox": request.Name})
	return api.DeleteSandbox204Response{}, nil
}

// sandboxAccess requires a role that allowed accepts for the sandbox called
// name of the namespace that ns names, and returns that namespace, with ctx,
// which names it in the audit log. ns is the name of a namespace, in which
// the role of the caller applies, or the ID of one that no longer exists,
// in which the role of the caller in every namespace applies: a namespace
// delete leaves the sandboxes of the namespace. While namespaces are off,
// serverWide requires the role, and only the default namespace has
// sandboxes.
func (a *API) sandboxAccess(ctx context.Context, ns, name string, allowed func(auth.Role) bool, serverWide func(context.Context) error) (context.Context, owner.Namespace, error) {
	if !a.NamespacesEnabled() {
		if err := serverWide(ctx); err != nil {
			return nil, owner.Namespace{}, err
		}
		if ns != namespace.DefaultName {
			return nil, owner.Namespace{}, sandboxError(name, owner.ErrNotFound)
		}
		return ctx, owner.Namespace{Name: namespace.DefaultName}, nil
	}
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return nil, owner.Namespace{}, err
	}
	var role auth.Role
	var audited namespace.Namespace
	access, err := a.namespaceRequests.Get(ctx, user, ns)
	switch {
	case err == nil:
		role, audited = access.Role, access.Namespace
	case errors.Is(err, namespace.ErrNotFound):
		var deleted owner.Namespace
		if role, deleted, err = a.deletedSandboxNamespace(ctx, ns); err != nil {
			return nil, owner.Namespace{}, err
		}
		audited = namespace.Namespace{ID: deleted.ID, Name: deleted.Name}
	default:
		return nil, owner.Namespace{}, err
	}
	switch {
	case !role.IsSet():
		return nil, owner.Namespace{}, sandboxError(name, owner.ErrNotFound)
	case !allowed(role):
		return nil, owner.Namespace{}, errInsufficientPermissions
	}
	return withAuditNamespace(ctx, audited), owner.NamespaceOf(audited), nil
}

// deletedSandboxNamespace returns the namespace with the ID id, which no
// longer exists, with the role of the caller in it: the role of the caller
// in every namespace while sandboxes of the namespace stay on the host, and
// otherwise auth.RoleNone. A caller with that role sees every namespace
// that exists, so an ID reaches none of them.
func (a *API) deletedSandboxNamespace(ctx context.Context, id string) (auth.Role, owner.Namespace, error) {
	visible, every, err := a.sandboxNamespaces(ctx)
	if err != nil || !every.IsSet() || visible[id] {
		return auth.RoleNone, owner.Namespace{}, err
	}
	infos, err := a.sandboxes.List(ctx)
	if err != nil {
		return auth.RoleNone, owner.Namespace{}, err
	}
	i := slices.IndexFunc(infos, func(info owner.Info) bool { return info.Namespace.ID == id })
	if i < 0 {
		return auth.RoleNone, owner.Namespace{}, nil
	}
	return every, infos[i].Namespace, nil
}

// SandboxNamespace returns the namespace called name, the default one when
// name is empty, if the caller can see its DAGs. It returns an error that
// wraps namespace.ErrNotFound for a namespace that the caller cannot see,
// as for one that does not exist. While namespaces are off, it returns the
// default namespace, whatever name.
func (a *API) SandboxNamespace(ctx context.Context, name string) (namespace.Namespace, error) {
	if !a.NamespacesEnabled() {
		return namespace.Namespace{Name: namespace.DefaultName}, nil
	}
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return namespace.Namespace{}, err
	}
	access, err := a.namespaceRequests.Get(ctx, user, cmp.Or(name, namespace.DefaultName))
	if err != nil {
		return namespace.Namespace{}, err
	}
	return access.Namespace, nil
}

// sandboxError returns the API error of err, an error of a stop or a
// deletion of the sandbox called name.
func sandboxError(name string, err error) error {
	switch {
	case errors.Is(err, owner.ErrInUse):
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeConflict,
			Message:    err.Error(),
		}
	case errors.Is(err, owner.ErrNotFound):
		return &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("sandbox %q not found", name),
		}
	}
	return err
}
