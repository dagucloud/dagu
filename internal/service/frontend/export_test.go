// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package frontend

import (
	"net"

	"github.com/dagucloud/dagu/v2/internal/service/coordinator"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
)

// WorkerSandboxesForTest returns what reaches the sandboxes of the hosts of
// workers through c, as the server does.
func WorkerSandboxesForTest(c coordinator.Client) apiv1.WorkerSandboxes {
	return workerSandboxes{coordinator: c}
}

// WithTunnelForTest makes listener the listener of the tunnel of the
// server, which it serves as it serves a connected tunnel.
func WithTunnelForTest(listener net.Listener) ServerOption {
	return func(s *Server) {
		s.tunnel = testTunnel{listener: listener}
	}
}

// testTunnel is a connected tunnel without a public URL.
type testTunnel struct{ listener net.Listener }

func (testTunnel) PublicURL() string        { return "" }
func (t testTunnel) Listener() net.Listener { return t.listener }
