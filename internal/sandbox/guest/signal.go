// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package guest

import (
	"fmt"
	"os"
	"syscall"

	"github.com/dagucloud/dagu/v2/internal/cmn/signal"
)

// linuxSignals are the numbers of the signals of Linux on amd64 and arm64,
// by name. The host can be another system, whose numbers differ.
var linuxSignals = map[string]int{
	"SIGHUP": 1, "SIGINT": 2, "SIGQUIT": 3, "SIGILL": 4, "SIGTRAP": 5,
	"SIGABRT": 6, "SIGBUS": 7, "SIGFPE": 8, "SIGKILL": 9, "SIGUSR1": 10,
	"SIGSEGV": 11, "SIGUSR2": 12, "SIGPIPE": 13, "SIGALRM": 14, "SIGTERM": 15,
	"SIGSTKFLT": 16, "SIGCHLD": 17, "SIGCONT": 18, "SIGSTOP": 19, "SIGTSTP": 20,
	"SIGTTIN": 21, "SIGTTOU": 22, "SIGURG": 23, "SIGXCPU": 24, "SIGXFSZ": 25,
	"SIGVTALRM": 26, "SIGPROF": 27, "SIGWINCH": 28, "SIGIO": 29, "SIGPWR": 30,
	"SIGSYS": 31,
}

const linuxSIGKILL = 9

// linuxSignal returns the number in Linux of a signal of the host.
func linuxSignal(sig os.Signal) (int, error) {
	if s, ok := sig.(syscall.Signal); ok {
		if n, ok := linuxSignals[signal.GetSignalName(s)]; ok {
			return n, nil
		}
	}
	return 0, fmt.Errorf("signal %v has no counterpart in Linux", sig)
}

// linuxSignalName returns the name of a signal of Linux.
func linuxSignalName(n int) string {
	for name, number := range linuxSignals {
		if number == n {
			return name
		}
	}
	return fmt.Sprintf("signal %d", n)
}
