// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"context"
	"fmt"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/terminal"
)

// SandboxHost manages the named sandboxes of the host that the server runs
// on, for the API and the web terminal.
type SandboxHost interface {
	apiv1.ServerSandboxHost
	terminal.Sandboxes
	// Unsupported returns an error when Dagu never starts a sandbox on this
	// host, whatever the host adds, and nil otherwise.
	Unsupported() error
}

// WithSandboxHost sets the host whose sandboxes the server serves. Without
// it, the server serves none.
func WithSandboxHost(host SandboxHost) ServerOption {
	return func(s *Server) {
		s.sandboxHost = host
	}
}

// sandboxesOn reports whether the server serves sandboxes.
func (srv *Server) sandboxesOn() bool {
	return srv.sandboxHost != nil
}

// workerSandboxes returns what reaches the sandboxes of the hosts of
// workers, or nil without a coordinator.
func (srv *Server) workerSandboxes() *workerSandboxes {
	if srv.coordinatorClient == nil {
		return nil
	}
	return &workerSandboxes{coordinator: srv.coordinatorClient}
}

// sandboxShells returns what lets a terminal session run its shell in a
// sandbox, or nil while the server serves no sandboxes.
func (srv *Server) sandboxShells() *terminal.SandboxShells {
	if !srv.sandboxesOn() {
		return nil
	}
	workers := srv.workerSandboxes()
	host := func(ctx context.Context, id string) (terminal.Sandboxes, string, error) {
		switch {
		case id == "":
			return srv.sandboxHost, "", nil
		case workers == nil:
			return nil, "", fmt.Errorf("%w %q", apiv1.ErrSandboxHostNotFound, id)
		}
		host, err := workers.host(ctx, id)
		if err != nil {
			return nil, "", err
		}
		return host, host.worker, nil
	}
	permissions := srv.config.Server.Permissions
	return &terminal.SandboxShells{
		Allowed:   permissions[config.PermissionWriteDAGs] && permissions[config.PermissionRunDAGs],
		Host:      host,
		Namespace: srv.apiV1.SandboxNamespace,
	}
}
