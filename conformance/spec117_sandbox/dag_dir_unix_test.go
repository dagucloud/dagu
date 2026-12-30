// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/conformance/harness"
)

// dagDirDAG is a sandboxed DAG that runs a script beside it through DAG_DIR,
// with the step fields %s.
const dagDirDAG = `sandbox: { image: ` + alpine + ` }
steps:
  - id: load
    run: sh "$DAG_DIR/scripts/load.sh"
%s`

// A sandbox does not have the folder of the DAG, so a sandboxed step that reads
// DAG_DIR fails the run before its first step, and before it starts a sandbox,
// with an error that names dependencies.
func TestSandboxDAGDirWithoutDependencies(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	dagu.WriteFile("etl/etl.yaml", fmt.Sprintf(dagDirDAG, ""))
	result := dagu.Run("start", "etl/etl.yaml")
	result.ExpectExitCode(1)
	result.ExpectStderrContains(`step "load" uses DAG_DIR, but its sandbox does not have the folder of the DAG.` +
		"\nName the files that the DAG needs, such as: dependencies: [scripts]")
}

// Only a sandboxed step that reads DAG_DIR needs the folder of the DAG, and a
// working directory that an earlier step gives is not known before the run.
// So this run starts, and its first step reads DAG_DIR on the host.
func TestSandboxDAGDirOfOtherSteps(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	env := []string{"DAGU_HOME=" + filepath.Join(t.TempDir(), "dagu")}
	dagu.WriteFile("etl/scripts/load.sh", "echo loaded\n")
	dagu.WriteFile("etl/etl.yaml", `sandbox: { image: mirror.gcr.io/library/busybox:1.37 }
steps:
  - id: prepare
    sandbox: false
    run: test -f "$DAG_DIR/scripts/load.sh" && echo "$DAG_DIR"
    output: DIR
  - id: other
    depends: prepare
    run: echo done
  - id: load
    depends: prepare
    working_dir: ${DIR}
    run: sh "$DAG_DIR/scripts/load.sh"
`)
	// The sandboxed steps need a container runtime, so only the first step is
	// checked.
	dagu.RunWithEnv(env, "start", "etl/etl.yaml")

	status := dagu.RunWithEnv(env, "status", "--format", "json", "etl/etl.yaml")
	status.ExpectExitCode(0)
	var run struct {
		Steps []struct{ Name, Status string }
	}
	require.NoError(t, json.Unmarshal([]byte(status.Stdout()), &run))
	require.NotEmpty(t, run.Steps)
	require.Equal(t, "prepare", run.Steps[0].Name)
	require.Equal(t, "succeeded", run.Steps[0].Status)
}

// A sandboxed step sees DAG_DIR when the DAG has dependencies, whose copies
// are in the folder of the run, or when its working directory holds the
// folder of the DAG, here the one that the root gives.
func TestSandboxDAGDir(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.dagu.WriteFile("etl/scripts/load.sh", "echo loaded\n")
	h.dagu.WriteFile("etl/copies.yaml", fmt.Sprintf(dagDirDAG, "    dependencies: [scripts]\n"))
	h.dagu.WriteFile("etl/beside.yaml", "working_dir: .\n"+fmt.Sprintf(dagDirDAG, ""))

	for _, file := range []string{"etl/copies.yaml", "etl/beside.yaml"} {
		steps := h.run(t, 0, file)
		require.Equal(t, "loaded\n", steps["load"].Stdout, file)
	}
}
