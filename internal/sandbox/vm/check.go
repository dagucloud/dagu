// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package vm

import (
	"runtime"

	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// Unsupported returns a *sandbox.HostError when this dagu never starts a
// sandbox on this Mac: it is the build for Intel Macs, on an Intel Mac or
// under Rosetta. Otherwise it returns nil.
func Unsupported() error {
	if runtime.GOARCH == "arm64" {
		return nil
	}
	need := sandbox.Need{
		What: "This Mac has an Intel CPU. Sandboxes run on Macs with Apple silicon.",
		Fix:  "Run the sandboxed steps on a Mac with Apple silicon, or on Linux.",
	}
	if translated, err := unix.SysctlUint32("sysctl.proc_translated"); err == nil && translated == 1 {
		need = sandbox.Need{
			What: "This dagu is built for Intel Macs and runs under Rosetta.",
			Fix:  "Install the dagu built for Apple silicon (darwin/arm64).",
		}
	}
	return &sandbox.HostError{Missing: []sandbox.Need{need}, Unsupported: true}
}

// Check returns a *sandbox.HostError that lists what this Mac lacks to
// start a sandbox, or nil. verifyErr is the error of the verification of the
// programs, and fix says how to get them when it is not nil. Dagu needs a
// later macOS than the helper does, so a Mac that runs Dagu has a macOS that
// runs the VM.
func Check(verifyErr error, fix string) error {
	if err := Unsupported(); err != nil {
		return err
	}
	var missing []sandbox.Need
	if hv, err := unix.SysctlUint32("kern.hv_support"); err != nil || hv != 1 {
		missing = append(missing, sandbox.Need{
			What: "This Mac cannot run virtual machines, as when it is a virtual machine itself.",
			Fix:  "Run the sandboxed steps on a Mac that is not a virtual machine, or on Linux.",
		})
	}
	if verifyErr != nil {
		missing = append(missing, sandbox.Need{What: verifyErr.Error(), Fix: fix})
	}
	if len(missing) > 0 {
		return &sandbox.HostError{Missing: missing}
	}
	return nil
}
