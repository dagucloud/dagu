// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
)

// errNeedsLinux is the error of a check on another system.
var errNeedsLinux = errors.New("the change to the restricted user needs Linux")

// isolation is not available on this system. A configuration with a restricted
// user makes each sandboxed agent step fail.
type isolation struct{ home string }

// isolate fails: the restricted user exists on Linux only.
func isolate(_ context.Context, req Request, _ *Step) (*Step, error) {
	return nil, fmt.Errorf("agent step %q: %w: the configuration sets sandbox.mode: user", req.StepName, errNeedsLinux)
}

// checkIsolationSupport fails: the restricted user exists on Linux only.
func checkIsolationSupport() error { return errNeedsLinux }

// makeCheckedTempDir makes nothing: no step runs with isolation on this
// system, so the temp folder needs no check.
func makeCheckedTempDir(string) (string, func() error, error) { return "", nil, nil }

// probeSwitch fails: the restricted user exists on Linux only.
func probeSwitch(config.SandboxRange) (bool, error) { return false, errNeedsLinux }

func (*isolation) end(context.Context) error { return nil }

func (*isolation) started(int) error { return nil }

func (*isolation) abandon() {}

func (*isolation) prepare(*exec.Cmd, []string, func([]string) error) (func(), error) {
	return nil, errNeedsLinux
}

func (*isolation) setOutputTarget(target string) string { return target }

func (*isolation) shareReadOnly(string) error { return errNeedsLinux }

func (*isolation) shareReadOnlyTree(context.Context, string) error { return errNeedsLinux }

func (*isolation) tempDir(string) (string, func() error, error) { return "", nil, errNeedsLinux }

func (*isolation) readOnlyDir(string) (string, func() error, error) { return "", nil, errNeedsLinux }

func (*isolation) workTempDir(string) (string, func() error, error) { return "", nil, errNeedsLinux }

// ShareFolder takes no lock: a process outside Linux runs no sandboxed agent
// step.
func ShareFolder(context.Context, string, io.Writer) (func(), error) { return func() {}, nil }

// writableBy reports no folder: a process outside Linux has no restricted user.
func writableBy(string, idRange) bool { return false }

// inWorkDir reports no path: a process outside Linux has no restricted user.
func inWorkDir(string, string) bool { return false }
