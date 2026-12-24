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
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// SandboxHost manages the named sandboxes of the host that the server runs
// on (Spec 117, "UI and REST API").
type SandboxHost interface {
	// List returns the sandboxes of the namespace called namespace, or of
	// every namespace when it is empty.
	List(ctx context.Context, namespace string) ([]SandboxInfo, error)
	// Stop stops a sandbox and keeps its files. It returns an error that
	// wraps ErrSandboxInUse or ErrSandboxNotFound when it cannot.
	Stop(ctx context.Context, namespace, name string) error
	// Delete deletes a sandbox and its files. It returns an error that
	// wraps ErrSandboxInUse or ErrSandboxNotFound when it cannot.
	Delete(ctx context.Context, namespace, name string) error
	// Check returns nil when the host can run a sandbox, a
	// *sandbox.HostError that says what it lacks, or another error when
	// the check failed.
	Check(ctx context.Context) error
}

// SandboxInfo is a named sandbox of the host.
type SandboxInfo struct {
	Namespace string
	Name      string
	Running   bool
	Image     string
	Digest    string
	// Size is the bytes that the sandbox holds, as last measured, or 0
	// before the first measure.
	Size int64
	// LastUsed is when a step or a shell last used the sandbox, or zero.
	LastUsed time.Time
	// Kept tells that a person opened a shell in the sandbox.
	Kept bool
	Uses []SandboxUse
}

// SandboxUse is a step that uses a sandbox now.
type SandboxUse struct {
	DAG  string
	Run  ir.DAGRunRef
	Step string
}

var (
	// ErrSandboxInUse is the error of a sandbox that a step or a shell uses.
	ErrSandboxInUse = errors.New("the sandbox is in use")
	// ErrSandboxNotFound is the error of a sandbox that does not exist.
	ErrSandboxNotFound = errors.New("no sandbox has the name")
)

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
// can see.
func (a *API) ListSandboxes(ctx context.Context, _ api.ListSandboxesRequestObject) (api.ListSandboxesResponseObject, error) {
	visible, err := a.sandboxNamespaces(ctx)
	if err != nil {
		return nil, err
	}
	scope := namespace.DefaultName
	if visible != nil {
		scope = ""
	}
	infos, err := a.sandboxes.List(ctx, scope)
	if err != nil {
		return nil, err
	}
	list := make([]api.Sandbox, 0, len(infos))
	// While namespaces are on, the caller sees every run of a namespace
	// that it sees.
	for _, info := range infos {
		switch {
		case visible == nil:
			if info.Uses, err = a.visibleSandboxUses(ctx, info.Uses); err != nil {
				return nil, err
			}
		case !visible[strings.ToLower(info.Namespace)]:
			continue
		}
		list = append(list, toSandbox(info))
	}
	slices.SortFunc(list, func(x, y api.Sandbox) int {
		return cmp.Or(cmp.Compare(x.Namespace, y.Namespace), cmp.Compare(x.Name, y.Name))
	})
	return api.ListSandboxes200JSONResponse{Sandboxes: list}, nil
}

// sandboxNamespaces returns the names, in lower case, of the namespaces
// whose DAGs the caller can see, or nil while namespaces are off, when every
// run is in the default namespace.
func (a *API) sandboxNamespaces(ctx context.Context) (map[string]bool, error) {
	if !a.NamespacesEnabled() {
		return nil, nil
	}
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return nil, err
	}
	access, err := a.namespaceRequests.List(ctx, user)
	if err != nil {
		return nil, err
	}
	visible := make(map[string]bool, len(access))
	for _, p := range access {
		visible[strings.ToLower(p.Namespace.Name)] = true
	}
	return visible, nil
}

// visibleSandboxUses returns the uses whose runs the caller can see while
// namespaces are off: those in the workspaces of its access. It reads the
// run of a use only for a caller limited to some workspaces.
func (a *API) visibleSandboxUses(ctx context.Context, uses []SandboxUse) ([]SandboxUse, error) {
	if len(uses) == 0 || a.workspaceFilterForContext(ctx) == nil {
		return uses, nil
	}
	visible := make([]SandboxUse, 0, len(uses))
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

func toSandbox(info SandboxInfo) api.Sandbox {
	s := api.Sandbox{
		Namespace: info.Namespace,
		Name:      info.Name,
		State:     api.SandboxStateStopped,
		Image:     info.Image,
		Digest:    info.Digest,
		Size:      info.Size,
		Kept:      info.Kept,
		Uses:      make([]api.SandboxUse, 0, len(info.Uses)),
	}
	if info.Running {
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
	visible, err := a.sandboxNamespaces(ctx)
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

// StopSandbox stops a sandbox of the namespace and keeps its files.
func (a *API) StopSandbox(ctx context.Context, request api.StopSandboxRequestObject) (api.StopSandboxResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	if err := a.requireOperatorInScope(ctx); err != nil {
		return nil, err
	}
	if err := a.sandboxes.Stop(ctx, a.sandboxNamespace(ctx), request.Name); err != nil {
		return nil, sandboxError(request.Name, err)
	}
	a.logAudit(ctx, audit.CategorySandbox, "sandbox_stop", map[string]any{"sandbox": request.Name})
	return api.StopSandbox204Response{}, nil
}

// DeleteSandbox deletes a sandbox of the namespace and its files.
func (a *API) DeleteSandbox(ctx context.Context, request api.DeleteSandboxRequestObject) (api.DeleteSandboxResponseObject, error) {
	if err := a.requireRoleInScope(ctx, auth.Role.IsAdmin, a.requireAdmin); err != nil {
		return nil, err
	}
	if err := a.sandboxes.Delete(ctx, a.sandboxNamespace(ctx), request.Name); err != nil {
		return nil, sandboxError(request.Name, err)
	}
	a.logAudit(ctx, audit.CategorySandbox, "sandbox_delete", map[string]any{"sandbox": request.Name})
	return api.DeleteSandbox204Response{}, nil
}

// SandboxNamespace returns the name of the namespace called name, the
// default one when name is empty, if the caller can see its DAGs. It returns
// an error that wraps namespace.ErrNotFound for a namespace that the caller
// cannot see, as for one that does not exist. While namespaces are off, it
// returns the default namespace, whatever name.
func (a *API) SandboxNamespace(ctx context.Context, name string) (string, error) {
	if !a.NamespacesEnabled() {
		return namespace.DefaultName, nil
	}
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return "", err
	}
	access, err := a.namespaceRequests.Get(ctx, user, cmp.Or(name, namespace.DefaultName))
	if err != nil {
		return "", err
	}
	return access.Namespace.Name, nil
}

// sandboxNamespace returns the name of the namespace whose sandbox a request
// addresses: that of its scope while namespaces are on, and otherwise the
// default one.
func (a *API) sandboxNamespace(ctx context.Context) string {
	if scope, ok := namespaceScopeFrom(ctx); ok {
		return scope.Namespace.Name
	}
	return namespace.DefaultName
}

// sandboxError returns the API error of err, an error of a stop or a
// deletion of the sandbox called name.
func sandboxError(name string, err error) error {
	switch {
	case errors.Is(err, ErrSandboxInUse):
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeConflict,
			Message:    err.Error(),
		}
	case errors.Is(err, ErrSandboxNotFound):
		return &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("sandbox %q not found", name),
		}
	}
	return err
}
