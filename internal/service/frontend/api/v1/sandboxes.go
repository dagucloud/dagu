// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
)

// SandboxHost manages the named sandboxes of a host (Spec 117, "UI and REST
// API").
type SandboxHost interface {
	// List returns the sandboxes of every namespace.
	List(ctx context.Context) ([]storage.Info, error)
	// Stop stops a sandbox and keeps its files. It returns once the
	// sandbox agreed, with the Ending of the stop, which goes on whatever
	// ctx does, or an error that wraps client.ErrInUse or storage.ErrNotFound
	// when it cannot.
	Stop(ctx context.Context, ns storage.Namespace, name string) (client.Ending, error)
	// Delete deletes a sandbox and its files, as Stop stops it.
	Delete(ctx context.Context, ns storage.Namespace, name string) (client.Ending, error)
	// Check returns nil when the host can run a sandbox, a
	// *sandbox.HostError that says what it lacks, or another error when
	// the check failed.
	Check(ctx context.Context) error
	// SignIns returns, for each agent CLI that a person can sign in,
	// whether it has a sign-in for ns.
	SignIns(ctx context.Context, ns storage.Namespace) ([]storage.SignIn, error)
	// SignOut deletes the sign-in of the agent CLI cli for ns. It returns
	// an error that wraps storage.ErrNotFound when there is none.
	SignOut(ctx context.Context, ns storage.Namespace, cli string) error
	// Settings returns the settings of the host.
	Settings(ctx context.Context) (storage.SettingsReport, error)
	// SetSettings makes set what a person set on the host, in place of all
	// set before, and returns the settings then. It returns an error that
	// wraps storage.ErrSetByConfiguration or storage.ErrInvalidSetting when it
	// cannot.
	SetSettings(ctx context.Context, set storage.HostSettings) (storage.SettingsReport, error)
}

// ServerSandboxHost manages the named sandboxes of the host that the server
// runs on.
type ServerSandboxHost interface {
	SandboxHost
	// ID returns the ID of the folder of the sandboxes of the host, which
	// every process that shares the folder reports.
	ID() (string, error)
	// Unsupported returns an error when Dagu never starts a sandbox on this
	// host, whatever the host adds, and nil otherwise.
	Unsupported() error
	// Limits returns the limits that bound the sandboxes of the host
	// together.
	Limits() (storage.Limits, error)
	// Defaults returns what a sandbox that Dagu makes on the host gets for
	// a key that is left out.
	Defaults() (storage.Defaults, error)
}

// sandboxesPath is the first segment of the paths of the sandbox endpoints.
const sandboxesPath = "sandboxes"

// WorkerSandboxes reach the named sandboxes of the hosts of workers
// (Spec 117, "Workers").
type WorkerSandboxes interface {
	// Hosts returns the hosts of the workers that manage the named
	// sandboxes of their host, one for each folder of sandboxes. When the
	// workers of some coordinators cannot be read, it returns the hosts of
	// the others, with an error whose text the API shows to any caller who
	// sees a namespace.
	Hosts(ctx context.Context) ([]WorkerSandboxHost, error)
	// Host returns the named sandboxes of the host whose folder has the ID
	// id, with the worker that answers for it. It returns an error that
	// wraps ErrSandboxHostNotFound when no worker reports the host,
	// ErrSandboxHostOffline when none of them is connected, and
	// ErrSandboxCallFailed when the workers cannot be read. Its calls
	// return an error that wraps coordinator.ErrSandboxCallNotTaken when the
	// worker did not answer, ErrSandboxCallFailed when they failed before,
	// and ErrSandboxAnswerLost when the answer of the worker was lost.
	Host(ctx context.Context, id string) (SandboxHost, string, error)
}

// WorkerSandboxHost is a host of the sandboxes of workers.
type WorkerSandboxHost struct {
	// ID is the ID of the folder of the sandboxes, and Name what people
	// know the host by.
	ID   string
	Name string
	// Ready tells that a worker of the host can run a sandbox, and
	// Connected that one sent a heartbeat lately.
	Ready     bool
	Connected bool
	// Workers are the IDs of the workers of the host, in order.
	Workers []string
}

var (
	// ErrSandboxHostNotFound is the error of a host of sandboxes that no
	// worker reports.
	ErrSandboxHostNotFound = errors.New("no host of sandboxes has the ID")
	// ErrSandboxHostOffline is the error of a host of sandboxes whose
	// workers are not connected.
	ErrSandboxHostOffline = errors.New("no worker of the host is connected")
	// ErrSandboxCallFailed is the error of a call to the sandboxes of a
	// worker that failed before the worker took it, so that it did
	// nothing.
	ErrSandboxCallFailed = errors.New("the server could not call the worker")
	// ErrSandboxAnswerLost is the error of a call to the sandboxes of a
	// worker that the worker took, and whose answer was lost, so that what
	// it did is unknown.
	ErrSandboxAnswerLost = errors.New("lost the answer of the worker")
)

// errNoSandboxes answers a caller inside the process, which no route
// refuses, while the API serves no sandbox.
var errNoSandboxes = &Error{
	HTTPStatus: http.StatusNotFound,
	Code:       api.ErrorCodeNotFound,
	Message:    "This server does not manage sandboxes",
}

// WithSandboxHost sets the host of the server, whose sandboxes the API
// serves. Without it, the API answers no sandbox endpoint.
func WithSandboxHost(host ServerSandboxHost) APIOption {
	return func(a *API) {
		a.sandboxes = host
	}
}

// WithWorkerSandboxes sets what reaches the sandboxes of the hosts of
// workers, which the API then serves too.
func WithWorkerSandboxes(workers WorkerSandboxes) APIOption {
	return func(a *API) {
		a.workerSandboxes = workers
	}
}

// sandboxesOn reports whether the API serves the sandbox endpoints.
func (a *API) sandboxesOn() bool {
	return a.sandboxes != nil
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

// ListSandboxes lists the sandboxes of a host in the namespaces whose DAGs
// the caller can see. To a caller who can see the DAGs of every namespace,
// it lists those of namespaces that no longer exist too, and on the host of
// a worker those of namespaces that only the registry of that host holds.
func (a *API) ListSandboxes(ctx context.Context, request api.ListSandboxesRequestObject) (api.ListSandboxesResponseObject, error) {
	host, worker, err := a.sandboxHost(ctx, request.Params.Host)
	if err != nil {
		return nil, err
	}
	// Sandboxes are read before namespaces, so that the sandbox of a
	// namespace created meanwhile is not taken for one of a deleted one.
	infos, err := host.List(ctx)
	if err != nil {
		return nil, sandboxHostError(err)
	}
	visible, every, err := a.sandboxNamespaces(ctx)
	if err != nil {
		return nil, err
	}
	list := make([]api.Sandbox, 0, len(infos))
	for _, info := range infos {
		var deletedID, hostID *string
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
		case !every.IsSet():
			continue
		case worker != "" && !info.Namespace.Remote:
			// A run that the host of the worker started itself made the
			// sandbox in a namespace of the registry of that host.
			hostID = &info.Namespace.ID
		default:
			// The namespace no longer exists: a caller who sees every
			// namespace sees each one that exists.
			deletedID = &info.Namespace.ID
		}
		sandbox := toSandbox(info)
		sandbox.DeletedNamespaceId = deletedID
		sandbox.HostNamespaceId = hostID
		list = append(list, sandbox)
	}
	slices.SortFunc(list, func(x, y api.Sandbox) int {
		return cmp.Or(cmp.Compare(x.Namespace, y.Namespace),
			cmp.Compare(valueOf(x.DeletedNamespaceId), valueOf(y.DeletedNamespaceId)),
			cmp.Compare(valueOf(x.HostNamespaceId), valueOf(y.HostNamespaceId)),
			cmp.Compare(x.Name, y.Name))
	})
	return api.ListSandboxes200JSONResponse{Sandboxes: list}, nil
}

// ListSandboxHosts lists the host of the server, and the hosts of the
// workers that manage the sandboxes of their host, to a caller who can see
// the DAGs of a namespace.
func (a *API) ListSandboxHosts(ctx context.Context, _ api.ListSandboxHostsRequestObject) (api.ListSandboxHostsResponseObject, error) {
	if err := a.requireSandboxViewer(ctx); err != nil {
		return nil, err
	}
	if !a.sandboxesOn() {
		return nil, errNoSandboxes
	}
	serverID, err := a.sandboxes.ID()
	if err != nil {
		return nil, err
	}
	name, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("read the name of the host of the server: %w", err)
	}
	server := api.SandboxHost{Id: serverID, Name: name, Server: true, Connected: true, Workers: []string{}}
	resp := api.ListSandboxHosts200JSONResponse{Hosts: []api.SandboxHost{server}}
	if a.workerSandboxes != nil {
		workerHosts, err := a.workerSandboxes.Hosts(ctx)
		if err != nil {
			resp.WorkersError = new(err.Error())
		}
		for _, h := range workerHosts {
			if h.ID == serverID {
				// The workers share the folder of the server.
				resp.Hosts[0].Workers = append(resp.Hosts[0].Workers, h.Workers...)
				continue
			}
			resp.Hosts = append(resp.Hosts, api.SandboxHost{
				Id: h.ID, Name: h.Name, Ready: &h.Ready, Connected: h.Connected, Workers: h.Workers,
			})
		}
	}
	return resp, nil
}

// sandboxHost returns the host of a worker whose ID is id, with the worker
// that answers for it, or the host of the server and "" when id is nil.
func (a *API) sandboxHost(ctx context.Context, id *string) (SandboxHost, string, error) {
	switch {
	case !a.sandboxesOn():
		return nil, "", errNoSandboxes
	case id == nil:
		return a.sandboxes, "", nil
	case a.workerSandboxes == nil:
		return nil, "", sandboxHostError(fmt.Errorf("%w %q", ErrSandboxHostNotFound, *id))
	}
	host, worker, err := a.workerSandboxes.Host(ctx, *id)
	if err != nil {
		return nil, "", sandboxHostError(err)
	}
	return host, worker, nil
}

// requireSandboxViewer requires a caller who can see the DAGs of a
// namespace.
func (a *API) requireSandboxViewer(ctx context.Context) error {
	visible, _, err := a.sandboxNamespaces(ctx)
	if err != nil {
		return err
	}
	if a.NamespacesEnabled() && len(visible) == 0 {
		return errInsufficientPermissions
	}
	return nil
}

// sandboxHostError returns the API error of err, an error of a call to the
// sandboxes of a worker, or err for another.
func sandboxHostError(err error) error {
	switch {
	case errors.Is(err, ErrSandboxHostNotFound):
		return &Error{HTTPStatus: http.StatusNotFound, Code: api.ErrorCodeNotFound, Message: err.Error()}
	case errors.Is(err, coordinator.ErrSandboxCallNotTaken):
		return &Error{HTTPStatus: http.StatusGatewayTimeout, Code: api.ErrorCodeTimeout, Message: err.Error()}
	case errors.Is(err, ErrSandboxHostOffline), errors.Is(err, ErrSandboxCallFailed):
		return &Error{HTTPStatus: http.StatusServiceUnavailable, Code: api.ErrorCodeInternalError, Message: err.Error()}
	case errors.Is(err, ErrSandboxAnswerLost):
		return &Error{HTTPStatus: http.StatusBadGateway, Code: api.ErrorCodeBadGateway, Message: err.Error()}
	}
	return err
}

// isSandboxCallFailure reports whether err tells that a call to the
// sandboxes of a worker failed, rather than what the worker answered.
func isSandboxCallFailure(err error) bool {
	return errors.Is(err, coordinator.ErrSandboxCallNotTaken) || errors.Is(err, ErrSandboxHostOffline) ||
		errors.Is(err, ErrSandboxCallFailed) || errors.Is(err, ErrSandboxAnswerLost)
}

// sandboxNamespaces returns the IDs of the namespaces whose DAGs the caller
// can see, as storage.Namespace has them, or nil while namespaces are off,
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
		visible[storage.NamespaceOf(p.Namespace).ID] = true
	}
	return visible, auth.ServerRole(user.Role, user.WorkspaceAccess), nil
}

// visibleSandboxUses returns the uses whose runs the caller can see while
// namespaces are off: those in the workspaces of its access. It reads the
// run of a use only for a caller limited to some workspaces.
func (a *API) visibleSandboxUses(ctx context.Context, uses []storage.Use) ([]storage.Use, error) {
	if len(uses) == 0 || a.workspaceFilterForContext(ctx) == nil {
		return uses, nil
	}
	visible := make([]storage.Use, 0, len(uses))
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

func toSandbox(info storage.Info) api.Sandbox {
	s := api.Sandbox{
		Namespace: info.Namespace.Name,
		Name:      info.Name,
		Image:     info.Image,
		Digest:    info.Digest.String(),
		Size:      info.Size,
		Uses:      make([]api.SandboxUse, 0, len(info.Uses)),
	}
	if info.CPUs > 0 {
		s.Cpus, s.Memory, s.Disk = &info.CPUs, &info.Memory, &info.Disk
	}
	switch info.State {
	case storage.StateRunning:
		s.State = api.SandboxStateRunning
	case storage.StateStopping:
		s.State = api.SandboxStateStopping
	case storage.StateStopped:
		s.State = api.SandboxStateStopped
	}
	if info.Unsaved != "" {
		s.Unsaved = &info.Unsaved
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

// CheckSandboxHost says what a host lacks to run a sandbox, and whether
// this Dagu ever runs one there, to a caller who can see the DAGs of a
// namespace.
func (a *API) CheckSandboxHost(ctx context.Context, request api.CheckSandboxHostRequestObject) (api.CheckSandboxHostResponseObject, error) {
	if err := a.requireSandboxViewer(ctx); err != nil {
		return nil, err
	}
	host, _, err := a.sandboxHost(ctx, request.Params.Host)
	if err != nil {
		return nil, err
	}
	check := api.SandboxHostCheck{Supported: true, Missing: []api.SandboxHostNeed{}}
	err = host.Check(ctx)
	var hostErr *sandbox.HostError
	switch {
	case err == nil:
	case isSandboxCallFailure(err):
		return nil, sandboxHostError(err)
	case errors.As(err, &hostErr):
		check.Supported = !hostErr.Unsupported
		for _, need := range hostErr.Missing {
			n := api.SandboxHostNeed{What: need.What}
			if need.Fix != "" {
				n.Fix = &need.Fix
			}
			check.Missing = append(check.Missing, n)
		}
	default:
		return nil, &Error{
			HTTPStatus: http.StatusInternalServerError,
			Code:       api.ErrorCodeInternalError,
			Message:    "Dagu could not check the host: " + err.Error(),
		}
	}
	return api.CheckSandboxHost200JSONResponse(check), nil
}

// sandboxEndWait bounds how long a stop or a deletion waits for the end of
// the sandbox, the wait for its agreement included, below the time limits
// of browsers, of this server, and of common reverse proxies. The save of
// a stop can take minutes, and goes on.
const sandboxEndWait = 10 * time.Second

// StopSandbox stops a sandbox and keeps its files.
func (a *API) StopSandbox(ctx context.Context, request api.StopSandboxRequestObject) (api.StopSandboxResponseObject, error) {
	if err := a.isAllowed(config.PermissionRunDAGs); err != nil {
		return nil, err
	}
	host, worker, err := a.sandboxHost(ctx, request.Params.Host)
	if err != nil {
		return nil, err
	}
	ctx, ns, err := a.sandboxAccess(ctx, host, request.Namespace, request.Name, auth.Role.CanExecute, a.requireOperatorOrAbove)
	if err != nil {
		return nil, err
	}
	if sandbox.CheckName(request.Name) != nil {
		return nil, sandboxError(request.Name, storage.ErrNotFound)
	}
	ended, err := a.endSandbox(ctx, "sandbox_stop", host.Stop, ns, request.Name, request.Params.Host, worker)
	switch {
	case err != nil:
		return nil, err
	case ended:
		return api.StopSandbox204Response{}, nil
	}
	return api.StopSandbox202Response{}, nil
}

// DeleteSandbox deletes a sandbox and its files.
func (a *API) DeleteSandbox(ctx context.Context, request api.DeleteSandboxRequestObject) (api.DeleteSandboxResponseObject, error) {
	host, worker, err := a.sandboxHost(ctx, request.Params.Host)
	if err != nil {
		return nil, err
	}
	ctx, ns, err := a.sandboxAccess(ctx, host, request.Namespace, request.Name, auth.Role.IsAdmin, a.requireAdmin)
	if err != nil {
		return nil, err
	}
	if sandbox.CheckName(request.Name) != nil {
		return nil, sandboxError(request.Name, storage.ErrNotFound)
	}
	ended, err := a.endSandbox(ctx, "sandbox_delete", host.Delete, ns, request.Name, request.Params.Host, worker)
	switch {
	case err != nil:
		return nil, err
	case ended:
		return api.DeleteSandbox204Response{}, nil
	}
	return api.DeleteSandbox202Response{}, nil
}

// endSandbox runs end, a stop or a deletion of the sandbox name of ns, and
// audits it as action once the sandbox agreed, also when the caller left.
// It reports whether the sandbox ended within a.sandboxEndWait. Past it, or
// when the worker lost the answer of the end, the end goes on, and the log
// of the host of the sandbox gets the error of an end that fails: that of
// the server for a sandbox of its host, and that of the worker otherwise.
func (a *API) endSandbox(ctx context.Context, action string, end func(context.Context, storage.Namespace, string) (client.Ending, error), ns storage.Namespace, name string, host *string, worker string) (bool, error) {
	endCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.sandboxEndWait)
	defer cancel()
	ending, err := end(endCtx, ns, name)
	if errors.Is(err, context.DeadlineExceeded) {
		return false, &Error{
			HTTPStatus: http.StatusGatewayTimeout,
			Code:       api.ErrorCodeTimeout,
			Message:    fmt.Sprintf("the sandbox %s did not answer within %s", name, a.sandboxEndWait),
		}
	}
	if err := a.auditSandboxAction(ctx, action, name, host, worker, err); err != nil {
		return false, err
	}
	switch err := ending.Wait(endCtx); {
	case err == nil:
		return true, nil
	case errors.Is(err, context.DeadlineExceeded) && worker == "":
		go logSandboxEnd(context.WithoutCancel(ctx), action, ns, name, ending)
		return false, nil
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, ErrSandboxAnswerLost):
		// The worker logs each end of a sandbox of its host that fails.
		return false, nil
	default:
		return false, sandboxError(name, err)
	}
}

// logSandboxEnd waits for ending, the end of the sandbox name of ns that
// action began and that no caller waits for, and logs its error. It
// returns with the end, which comes whatever the server does.
func logSandboxEnd(ctx context.Context, action string, ns storage.Namespace, name string, ending client.Ending) {
	if err := ending.Wait(ctx); err != nil {
		logger.Error(ctx, "A stop or a deletion of a sandbox failed after its caller stopped waiting",
			tag.Operation(action), slog.String("namespace", ns.Name), tag.Name(name), tag.Error(err))
	}
}

// auditSandboxAction audits action on the sandbox called name, which err
// ended, and returns the API error of err, as auditHostAction does.
func (a *API) auditSandboxAction(ctx context.Context, action, name string, host *string, worker string, err error) error {
	return a.auditHostAction(ctx, action, map[string]any{"sandbox": name}, host, worker, err,
		func(err error) error { return sandboxError(name, err) })
}

// auditHostAction audits action on the sandboxes of a host with details,
// which err ended, and returns the API error that apiError gives for err.
// The audit log has an action that was done, and one whose answer the
// worker lost as of an unknown outcome, since the worker may have done it.
// Its entry names the host and the worker of an action on the host of a
// worker.
func (a *API) auditHostAction(ctx context.Context, action string, details map[string]any, host *string, worker string, err error, apiError func(error) error) error {
	lost := errors.Is(err, ErrSandboxAnswerLost)
	if err != nil && !lost {
		return apiError(err)
	}
	if worker != "" {
		details["host"] = *host
		details["worker"] = worker
	}
	if lost {
		details["outcome"] = "unknown"
	}
	// A caller that left once the worker had the action is audited too.
	a.logAudit(context.WithoutCancel(ctx), audit.CategorySandbox, action, details)
	if lost {
		return apiError(err)
	}
	return nil
}

// sandboxAccess requires a role that allowed accepts for the sandbox called
// name of the namespace that ns names on host, and returns that namespace,
// with ctx, which names it in the audit log. ns is the name of a namespace,
// in which the role of the caller applies, or the ID of one that the
// registry of the server does not hold, in which the role of the caller in
// every namespace applies: a namespace delete leaves the sandboxes of the
// namespace, and the host of a worker can have those of its own. While
// namespaces are off, serverWide requires the role, and only the default
// namespace has sandboxes.
func (a *API) sandboxAccess(ctx context.Context, host SandboxHost, ns, name string, allowed func(auth.Role) bool, serverWide func(context.Context) error) (context.Context, storage.Namespace, error) {
	if !a.NamespacesEnabled() {
		if err := serverWide(ctx); err != nil {
			return nil, storage.Namespace{}, err
		}
		if ns != namespace.DefaultName {
			return nil, storage.Namespace{}, sandboxError(name, storage.ErrNotFound)
		}
		return ctx, storage.Namespace{Name: namespace.DefaultName}, nil
	}
	user, err := a.namespaceCaller(ctx)
	if err != nil {
		return nil, storage.Namespace{}, err
	}
	var role auth.Role
	var audited namespace.Namespace
	access, err := a.namespaceRequests.Get(ctx, user, ns)
	switch {
	case err == nil:
		role, audited = access.Role, access.Namespace
	case errors.Is(err, namespace.ErrNotFound):
		var deleted storage.Namespace
		if role, deleted, err = a.deletedSandboxNamespace(ctx, host, ns); err != nil {
			return nil, storage.Namespace{}, err
		}
		audited = namespace.Namespace{ID: deleted.ID, Name: deleted.Name}
	default:
		return nil, storage.Namespace{}, err
	}
	switch {
	case !role.IsSet():
		return nil, storage.Namespace{}, sandboxError(name, storage.ErrNotFound)
	case !allowed(role):
		return nil, storage.Namespace{}, errInsufficientPermissions
	}
	return withAuditNamespace(ctx, audited), storage.NamespaceOf(audited), nil
}

// deletedSandboxNamespace returns the namespace with the ID id, which the
// registry of the server does not hold, with the role of the caller in it:
// the role of the caller in every namespace while sandboxes of the
// namespace stay on host, and otherwise auth.RoleNone. A caller with that
// role sees every namespace that exists, so an ID reaches none of them.
func (a *API) deletedSandboxNamespace(ctx context.Context, host SandboxHost, id string) (auth.Role, storage.Namespace, error) {
	visible, every, err := a.sandboxNamespaces(ctx)
	if err != nil || !every.IsSet() || visible[id] {
		return auth.RoleNone, storage.Namespace{}, err
	}
	infos, err := host.List(ctx)
	if err != nil {
		return auth.RoleNone, storage.Namespace{}, sandboxHostError(err)
	}
	i := slices.IndexFunc(infos, func(info storage.Info) bool { return info.Namespace.ID == id })
	if i < 0 {
		return auth.RoleNone, storage.Namespace{}, nil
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
	case errors.Is(err, client.ErrInUse):
		return &Error{
			HTTPStatus: http.StatusConflict,
			Code:       api.ErrorCodeConflict,
			Message:    err.Error(),
		}
	case errors.Is(err, storage.ErrNotFound):
		return &Error{
			HTTPStatus: http.StatusNotFound,
			Code:       api.ErrorCodeNotFound,
			Message:    fmt.Sprintf("sandbox %q not found", name),
		}
	}
	return sandboxHostError(err)
}
