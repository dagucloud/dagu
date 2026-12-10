// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package launcher

import (
	"os"
	"sync/atomic"
)

// coordinatorVariable gives a command that a process launches the address
// of the coordinator of the Dagu Desktop service, which the service
// registry does not list. Steps never see it: the base environment leaves
// out variables with its prefix.
const coordinatorVariable = "_DAGU_INTERNAL_DESKTOP_COORDINATOR"

// coordinatorAddress is the address that each launched command receives.
var coordinatorAddress atomic.Pointer[string]

// PassCoordinator gives each command launched afterwards address, the
// address of the coordinator of the Dagu Desktop service.
func PassCoordinator(address string) {
	coordinatorAddress.Store(&address)
}

// KeepCoordinator takes the coordinator address that the process that
// launched this one passed, if any, and passes it to the commands this
// process launches. Other processes that this process starts, such as
// steps, do not inherit it.
func KeepCoordinator() {
	address, ok := os.LookupEnv(coordinatorVariable)
	if !ok {
		return
	}
	_ = os.Unsetenv(coordinatorVariable)
	if address != "" {
		PassCoordinator(address)
	}
}

// Coordinator returns the coordinator address that this process passes to
// the commands it launches, or "" when it passes none.
func Coordinator() string {
	if address := coordinatorAddress.Load(); address != nil {
		return *address
	}
	return ""
}

// withCoordinator returns env with the coordinator address that this
// process passes, if any.
func withCoordinator(env []string) []string {
	if address := Coordinator(); address != "" {
		return append(env, coordinatorVariable+"="+address)
	}
	return env
}
