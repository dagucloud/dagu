// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"fmt"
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

// A sandbox does not have the folder of the DAG, so a sandboxed DAG that uses
// DAG_DIR fails before its first step, and before it starts a sandbox, with
// an error that names dependencies.
func TestSandboxDAGDirWithoutDependencies(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	dagu.WriteFile("etl/etl.yaml", fmt.Sprintf(dagDirDAG, ""))
	result := dagu.Run("start", "etl/etl.yaml")
	result.ExpectExitCode(1)
	result.ExpectStderrContains(`the DAG uses DAG_DIR, but the sandbox of step "load" does not have the folder of the DAG.` +
		"\nName the files that the DAG needs, such as: dependencies: [scripts]")
}

// A sandboxed step sees DAG_DIR when the DAG has dependencies, whose copies
// are in the folder of the run, or when its working directory holds the
// folder of the DAG.
func TestSandboxDAGDir(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.dagu.WriteFile("etl/scripts/load.sh", "echo loaded\n")
	h.dagu.WriteFile("etl/copies.yaml", fmt.Sprintf(dagDirDAG, "    dependencies: [scripts]\n"))
	h.dagu.WriteFile("etl/beside.yaml", fmt.Sprintf(dagDirDAG, "    working_dir: .\n"))

	for _, file := range []string{"etl/copies.yaml", "etl/beside.yaml"} {
		steps := h.run(t, 0, file)
		require.Equal(t, "loaded\n", steps["load"].Stdout, file)
	}
}
