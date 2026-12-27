// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package terminal

import (
	"context"
	"errors"
	"net/http"
	"os"

	"github.com/coder/websocket"
	"github.com/dagucloud/dagu/v2/internal/audit"
	"github.com/dagucloud/dagu/v2/internal/auth"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/license"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	authservice "github.com/dagucloud/dagu/v2/internal/service/auth"
	frontendauth "github.com/dagucloud/dagu/v2/internal/service/frontend/auth"
)

// Handler handles WebSocket connections for the terminal.
type Handler struct {
	authService    *authservice.Service
	auditService   *audit.Service
	licenseChecker license.Checker
	manager        *Manager
	shell          string         // empty when no session runs a shell on the host
	shellInTunnel  bool           // whether a session through the tunnel runs shell
	sandboxes      *SandboxShells // nil when no session runs in a sandbox
}

// The query parameters that run the shell of a session in a sandbox instead
// of the host: the name of a named sandbox, or the agent CLI whose sign-in
// runs in a sandbox of its own; its namespace; the image to make a named
// sandbox from if there is none; and the ID of its host, that of the server
// when absent.
const (
	sandboxParam   = "sandbox"
	signInParam    = "signIn"
	namespaceParam = "namespace"
	imageParam     = "image"
	hostParam      = "host"
)

// NewHandler creates a new terminal handler. A connection that acts as the
// socket user acts as the user that frontendauth.SocketUserMiddleware puts in
// its context. A connection that names a sandbox runs its shell there, and
// another runs shell on the host. The handler answers the first without
// sandboxes, and the second while shell is empty or, for a connection that
// came through the tunnel of the server, while shellInTunnel is false, as a
// path it does not serve.
func NewHandler(authSvc *authservice.Service, auditSvc *audit.Service, licenseChecker license.Checker, manager *Manager, shell string, shellInTunnel bool, sandboxes *SandboxShells) *Handler {
	return &Handler{
		authService:    authSvc,
		auditService:   auditSvc,
		licenseChecker: licenseChecker,
		manager:        manager,
		shell:          shell,
		shellInTunnel:  shellInTunnel,
		sandboxes:      sandboxes,
	}
}

// ServeHTTP handles WebSocket upgrade and terminal connection.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()

	user, socketUser := auth.UserFromContext(ctx)
	var err error
	if !socketUser {
		// Extract token from query parameter (WebSocket doesn't support custom headers during handshake)
		token := r.URL.Query().Get("token")
		if token == "" {
			http.Error(w, "Missing token", http.StatusUnauthorized)
			return
		}

		// Validate token and get user
		if user, err = h.authService.GetUserFromToken(ctx, token); err != nil {
			http.Error(w, "Invalid or expired token", http.StatusUnauthorized)
			return
		}
	}

	// Check admin role
	if !user.Role.IsAdmin() {
		http.Error(w, "Admin access required", http.StatusForbidden)
		return
	}

	target, err := h.sandboxTarget(auth.WithUser(ctx, user), r)
	switch {
	case errors.Is(err, errNoSandbox), errors.Is(err, errNoHostShell):
		http.NotFound(w, r)
		return
	case errors.Is(err, errSandboxNotAllowed):
		http.Error(w, "A terminal in a sandbox needs the permissions write_dags and run_dags of the server", http.StatusForbidden)
		return
	case errors.Is(err, errNoSandboxName):
		http.Error(w, "Name a sandbox or the agent CLI of a sign-in", http.StatusBadRequest)
		return
	case errors.Is(err, errSignInImage):
		http.Error(w, "A sign-in runs in a sandbox of the default image", http.StatusBadRequest)
		return
	case errors.Is(err, namespace.ErrNotFound):
		http.Error(w, "Namespace not found", http.StatusNotFound)
		return
	case errors.As(err, new(*sandboxHostError)):
		logger.Warn(ctx, "Failed to reach the host of a sandbox terminal", tag.Error(err))
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	case err != nil:
		logger.Error(ctx, "Failed to resolve the namespace of a sandbox terminal", tag.Error(err))
		http.Error(w, "Failed to resolve the namespace", http.StatusInternalServerError)
		return
	}

	// Get client IP address
	ipAddress, _ := auth.ClientIPFromContext(r.Context())

	var lease *sessionLease
	if h.manager != nil {
		lease, err = h.manager.Acquire()
		if err != nil {
			status := http.StatusTooManyRequests
			message := "Terminal session limit reached. Please close another terminal and try again."
			if err == ErrManagerShuttingDown {
				status = http.StatusServiceUnavailable
				message = "Terminal is shutting down. Please try again after the server restarts."
			}
			http.Error(w, message, status)
			return
		}
		defer lease.Release()
	}

	// Upgrade to WebSocket
	// InsecureSkipVerify allows any origin since access is already protected by token auth
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		InsecureSkipVerify: true,
	})
	if err != nil {
		return
	}

	// Create and run connection
	tc := NewConnection(user, h.shell, conn, ipAddress)
	tc.sandbox = target
	if lease != nil {
		if err := lease.Activate(tc); err != nil {
			_ = conn.Close(websocket.StatusTryAgainLater, "terminal unavailable")
			return
		}
		// Free the session slot as soon as the event loop exits, before
		// the potentially slow cleanup (process kill, I/O drain). The
		// connection stays in the sessions map for shutdown/force-kill
		// until defer lease.Release() runs after cleanup completes.
		tc.onSessionEnd = lease.ReleaseSlot
	}

	var managerCtx context.Context
	if h.manager != nil {
		managerCtx = h.manager.Context()
	}
	runCtx, cancelRun := mergeSessionContext(ctx, managerCtx)
	defer cancelRun()
	auditSvc := h.auditService
	if h.licenseChecker != nil && !h.licenseChecker.IsFeatureEnabled(license.FeatureAudit) {
		auditSvc = nil
	}
	_ = tc.Run(runCtx, auditSvc)
}

var (
	// errNoSandbox is the error of a request that names a sandbox of a
	// handler without sandboxes.
	errNoSandbox = errors.New("the terminal runs no shell in a sandbox")
	// errSandboxNotAllowed is the error of a request for a sandbox of a
	// server that does not let people write and run DAGs.
	errSandboxNotAllowed = errors.New("the server allows no shell in a sandbox")
	// errNoSandboxName is the error of a request for a sandbox without a
	// name and without the agent CLI of a sign-in, or with both, which never
	// gets a shell of the host instead.
	errNoSandboxName = errors.New("the sandbox has no name")
	// errSignInImage is the error of a request for a sign-in with an image.
	errSignInImage = errors.New("a sign-in takes no image")
	// errNoHostShell is the error of a request for a shell of the host of a
	// handler without one, or without one through the tunnel.
	errNoHostShell = errors.New("the terminal runs no shell on the host")
)

// sandboxHostError is the error of a request for a sandbox of a host that
// the server cannot reach, as one whose workers are gone.
type sandboxHostError struct{ err error }

func (e *sandboxHostError) Error() string {
	return "failed to reach the host of the sandbox: " + e.err.Error()
}

func (e *sandboxHostError) Unwrap() error { return e.err }

// sandboxTarget returns the sandbox that the request names, or nil for a
// shell of the host, which a handler without one refuses, as it refuses one
// through the tunnel unless shellInTunnel.
func (h *Handler) sandboxTarget(ctx context.Context, r *http.Request) (*sandboxTarget, error) {
	query := r.URL.Query()
	if !query.Has(sandboxParam) && !query.Has(signInParam) {
		_, inTunnel := frontendauth.TunnelClient(ctx)
		if h.shell == "" || inTunnel && !h.shellInTunnel {
			return nil, errNoHostShell
		}
		return nil, nil
	}
	if h.sandboxes == nil {
		return nil, errNoSandbox
	}
	if !h.sandboxes.Allowed {
		return nil, errSandboxNotAllowed
	}
	name, signIn := query.Get(sandboxParam), query.Get(signInParam)
	if (name == "") == (signIn == "") {
		return nil, errNoSandboxName
	}
	if signIn != "" && query.Has(imageParam) {
		return nil, errSignInImage
	}
	ns, err := h.sandboxes.Namespace(ctx, query.Get(namespaceParam))
	if err != nil {
		return nil, err
	}
	host := query.Get(hostParam)
	sandboxes, worker, err := h.sandboxes.Host(ctx, host)
	if err != nil {
		return nil, &sandboxHostError{err: err}
	}
	return &sandboxTarget{
		sandboxes: sandboxes,
		host:      host,
		worker:    worker,
		namespace: ns,
		name:      name,
		signIn:    signIn,
		image:     query.Get(imageParam),
	}, nil
}

func mergeSessionContext(requestCtx, managerCtx context.Context) (context.Context, context.CancelFunc) {
	if requestCtx == nil {
		requestCtx = context.Background()
	}
	if managerCtx == nil {
		return context.WithCancel(requestCtx)
	}

	ctx, cancel := context.WithCancel(requestCtx)
	stop := context.AfterFunc(managerCtx, cancel)
	return ctx, func() {
		stop()
		cancel()
	}
}

// GetDefaultShell returns the default shell for the current system.
func GetDefaultShell() string {
	if shell := os.Getenv("SHELL"); shell != "" {
		return shell
	}
	return "/bin/sh"
}
