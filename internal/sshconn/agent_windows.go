// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package sshconn

import (
	"cmp"
	"context"
	"net"
	"os"
	"strings"

	"github.com/Microsoft/go-winio"
)

// openSSHAgentPipe is the pipe of the OpenSSH Authentication Agent service,
// which Windows OpenSSH uses when SSH_AUTH_SOCK is unset.
const openSSHAgentPipe = `\\.\pipe\openssh-ssh-agent`

// agentAddress returns the socket or named pipe of the ssh-agent.
func agentAddress() string {
	return cmp.Or(os.Getenv("SSH_AUTH_SOCK"), openSSHAgentPipe)
}

func dialAgent(ctx context.Context, addr string) (net.Conn, error) {
	if strings.HasPrefix(addr, `\\.\pipe\`) {
		return winio.DialPipeContext(ctx, addr)
	}
	var dialer net.Dialer
	return dialer.DialContext(ctx, "unix", addr)
}
