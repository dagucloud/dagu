// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package sshconn

import (
	"context"
	"net"
	"os"
)

// agentAddress returns the socket of the ssh-agent, or empty for none.
func agentAddress() string {
	return os.Getenv("SSH_AUTH_SOCK")
}

func dialAgent(ctx context.Context, addr string) (net.Conn, error) {
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", addr)
}
