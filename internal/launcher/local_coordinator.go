// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package launcher

import (
	"net"
	"os"
	"strings"
	"sync/atomic"
)

// localCoordinatorVariable gives a command that start-all launches the
// addresses of the coordinator that start-all runs, as
// "<advertised>,<dialed>". Steps never see it: the base environment leaves
// out variables with its prefix.
const localCoordinatorVariable = "_DAGU_INTERNAL_LOCAL_COORDINATOR"

// localCoordinator is a coordinator that runs on this host.
type localCoordinator struct {
	// advertised is the address the service registry lists, which this host
	// may not resolve.
	advertised string
	// address is where processes on this host reach it.
	address string
}

var currentLocalCoordinator atomic.Pointer[localCoordinator]

// PassLocalCoordinator makes this process, and each command it launches
// afterwards, reach the coordinator advertised at advertised at listen, the
// address it listens on. A coordinator that listens on all interfaces is
// reached on loopback.
func PassLocalCoordinator(advertised, listen string) {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		host = "127.0.0.1"
		if ip.To4() == nil {
			host = "::1"
		}
	}
	currentLocalCoordinator.Store(&localCoordinator{
		advertised: advertised,
		address:    net.JoinHostPort(host, port),
	})
}

// KeepLocalCoordinator takes the coordinator that the process that launched
// this one passed, if any, and passes it to the commands this process
// launches. Other processes that this process starts, such as steps, do not
// inherit it.
func KeepLocalCoordinator() {
	value, ok := os.LookupEnv(localCoordinatorVariable)
	if !ok {
		return
	}
	_ = os.Unsetenv(localCoordinatorVariable)
	if advertised, address, ok := strings.Cut(value, ","); ok {
		currentLocalCoordinator.Store(&localCoordinator{advertised: advertised, address: address})
	}
}

// LocalCoordinatorAddress returns the address at which this host reaches the
// coordinator advertised at advertised, or "" when it knows none.
func LocalCoordinatorAddress(advertised string) string {
	if c := currentLocalCoordinator.Load(); c != nil && c.advertised == advertised {
		return c.address
	}
	return ""
}

// withLocalCoordinator returns env with the coordinator that this process
// passes, if any.
func withLocalCoordinator(env []string) []string {
	if c := currentLocalCoordinator.Load(); c != nil {
		return append(env, localCoordinatorVariable+"="+c.advertised+","+c.address)
	}
	return env
}
