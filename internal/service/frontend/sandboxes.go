// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/service/frontend/terminal"
)

// SandboxHost manages the named sandboxes of the host that the server runs
// on, for the API and the web terminal.
type SandboxHost interface {
	apiv1.SandboxHost
	terminal.Sandboxes
}

// WithSandboxHost sets the host whose sandboxes the server serves while
// experimental_sandbox is on. Without it, the server serves none.
func WithSandboxHost(host SandboxHost) ServerOption {
	return func(s *Server) {
		s.sandboxHost = host
	}
}

// sandboxesOn reports whether the server serves sandboxes.
func (srv *Server) sandboxesOn() bool {
	return srv.sandboxHost != nil && srv.config.SandboxEnabled
}

// sandboxShells returns what lets a terminal session run its shell in a
// sandbox, or nil while the server serves no sandboxes.
func (srv *Server) sandboxShells() *terminal.SandboxShells {
	if !srv.sandboxesOn() {
		return nil
	}
	return &terminal.SandboxShells{Sandboxes: srv.sandboxHost, Namespace: srv.apiV1.SandboxNamespace}
}
