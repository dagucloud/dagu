// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !linux

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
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
func probeSwitch(uint32, string) (bool, error) { return false, errNeedsLinux }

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

// Poisoned reports no failed end: a process outside Linux has no isolation.
func Poisoned() error { return nil }

// writableBy reports no folder: a process outside Linux has no restricted user.
func writableBy(string, uint32, uint32) bool { return false }

// inWorkDir reports no path: a process outside Linux has no restricted user.
func inWorkDir(string, string) bool { return false }
