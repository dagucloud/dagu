// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// sizes are the named sandboxes of a host as dagu sandbox ls --json lists
// them, with their CPUs and memory.
type sizes []struct {
	Name   string
	CPUs   int
	Memory int64
}

// listSizes returns the named sandboxes of h with their sizes.
func (h sandboxHost) listSizes(t *testing.T) sizes {
	t.Helper()
	ls := h.dagu.RunWithEnv(h.env, "sandbox", "ls", "--json")
	ls.ExpectExitCode(0)
	var listed sizes
	require.NoError(t, json.Unmarshal([]byte(ls.Stdout()), &listed))
	return listed
}

// awaitOwners waits until no process holds a file of the data directory of
// h, as once the owners of its sandboxes ended.
func (h sandboxHost) awaitOwners(t *testing.T) {
	t.Helper()
	require.Eventually(t, func() bool { return len(processesIn(h.dataDir())) == 0 },
		ownerWait, 100*time.Millisecond, "an owner of a sandbox is left")
}

// with returns h with the variables env added.
func (h sandboxHost) with(env ...string) sandboxHost {
	h.env = append(slices.Clone(h.env), env...)
	return h
}

// A step without cpus takes a named sandbox with the CPUs that it has. A
// sandbox that Dagu makes for a step or a shell without cpus gets the
// default of the host.
func TestSandboxSizes(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t, "DAGU_SANDBOX_DEFAULT_CPUS=1")
	require.Equal(t, "2\n", h.run(t, 0, "run_sizes_make.yaml")["cpus"].Stdout)
	require.Equal(t, "2\n", h.run(t, 0, "run_sizes_use.yaml")["cpus"].Stdout)
	require.Equal(t, "1\n", h.run(t, 0, "run_sizes_run.yaml")["cpus"].Stdout)
	shell := h.dagu.RunWithEnv(h.env, "sandbox", "shell", "conformance-shell", "--image", alpine, "--", "nproc")
	shell.ExpectExitCode(0)
	shell.ExpectStdout("1\n")

	listed := h.listSizes(t)
	require.Len(t, listed, 2)
	require.Equal(t, "conformance-shell", listed[0].Name)
	require.Equal(t, 1, listed[0].CPUs)
	require.Equal(t, "conformance-sizes", listed[1].Name)
	require.Equal(t, 2, listed[1].CPUs)
}

// A sandbox whose memory alone is over max_memory fails its step before the
// command, and the error names the size, the limit, and its key. A new
// sandbox without memory gets the default of the host, but never more than
// the limit.
func TestSandboxMaxMemory(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t, "DAGU_SANDBOX_MAX_MEMORY=1GiB")
	steps := h.run(t, 1, "run_limit_large.yaml")
	large := steps["large"]
	require.Equal(t, "failed", large.Status)
	require.Contains(t, large.Error, "the sandbox asks for 2GiB of memory, over the 1GiB of sandbox.max_memory of this host")
	require.Empty(t, large.Stdout)
	require.Equal(t, "succeeded", steps["capped"].Status, steps["capped"].Error)

	listed := h.listSizes(t)
	require.Len(t, listed, 1)
	require.Equal(t, int64(1<<30), listed[0].Memory)
}

// While the running sandboxes hold all of max_memory, a step whose sandbox
// does not fit waits, and its log says what it needs, what they hold, and
// the limit. Once the other sandbox is idle, Dagu stops it, and the step
// runs.
func TestSandboxMemoryWait(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t, "DAGU_SANDBOX_MAX_MEMORY=1GiB")
	steps := h.run(t, 0, "run_limit_wait.yaml")
	require.Equal(t, "one\n", steps["one"].Stdout)
	require.Equal(t, "two\n", steps["two"].Stdout)
	// The step that asks second can look while the first waits for its
	// share: then nothing runs yet, and the log says that the first waits.
	require.Regexp(t, `The sandbox needs 1GiB of memory, and the sandboxes that run on this host hold (1GiB|0GiB) of the 1GiB of sandbox.max_memory.`,
		steps["one"].Stderr+steps["two"].Stderr)
}

// When max_disk is reached, Dagu deletes no sandbox: a step that makes
// another fails, and its error names the named sandboxes of its namespace
// that no step uses, with their sizes, and the command that deletes one.
func TestSandboxDiskFull(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.run(t, 0, "run_named_install.yaml")
	look := h.with("DAGU_SANDBOX_MAX_DISK=1MiB").run(t, 1, "run_unnamed.yaml")["look"]
	require.Contains(t, look.Error, "and sandbox.max_disk is 1MiB")
	require.Contains(t, look.Error, "The named sandboxes of this namespace that no step or shell uses are conformance-tool (")
	require.Contains(t, look.Error, `or with "dagu sandbox rm --namespace default conformance-tool"`)
	require.Equal(t, "conformance-tool", h.listSizes(t)[0].Name)
}

// Dagu deletes a named sandbox by itself only when keep_unused is set: then
// one that no step and no shell used for that long, as another sandbox
// starts or ends.
func TestSandboxKeepUnused(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.run(t, 0, "run_named_install.yaml")
	h.dagu.RunWithEnv(h.env, "sandbox", "stop", "conformance-tool").ExpectExitCode(0)
	// Once the sandbox of the run is gone with its run, no process of Dagu
	// is left to delete anything.
	h.run(t, 0, "run_unnamed.yaml")
	h.awaitOwners(t)
	require.Len(t, h.listSizes(t), 1, "no sandbox is deleted by default")

	h.with("DAGU_SANDBOX_KEEP_UNUSED=1ms").run(t, 0, "run_unnamed.yaml")
	h.awaitOwners(t)
	require.Empty(t, h.listSizes(t))
}
