// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package sshconn

import (
	"net"
	"os"
)

// agentAddress returns the socket of the ssh-agent, or empty for none.
func agentAddress() string {
	return os.Getenv("SSH_AUTH_SOCK")
}

func dialAgent(addr string) (net.Conn, error) {
	return net.Dial("unix", addr)
}
