// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// runBesideDAG runs the one step of yaml in an empty folder of the run, with
// DAG_DIR set to a folder that holds data.txt, scripts/load.sh, and the
// files that files names, and returns the error of the step.
func runBesideDAG(t *testing.T, yaml string, files ...string) error {
	t.Helper()
	dagDir, runDir := t.TempDir(), t.TempDir()
	writeExecutable(t, filepath.Join(dagDir, "scripts", "load.sh"), "#!/bin/sh\necho loaded\n")
	require.NoError(t, os.WriteFile(filepath.Join(dagDir, "data.txt"), nil, 0o600))
	for _, name := range files {
		require.NoError(t, os.WriteFile(filepath.Join(runDir, name), nil, 0o600))
	}
	dag, err := spec.LoadYAML(t.Context(), []byte(yaml))
	require.NoError(t, err)

	ctx := runtime.NewContext(context.Background(), dag, "run-1", "dag.log",
		runtime.WithWorkDir(runDir), runtime.WithDAGDir(dagDir))

	node := runtime.NewNode(dag.Steps[0], runtime.NodeState{})
	node.Init()
	require.NoError(t, node.Prepare(ctx, t.TempDir(), "run-1"))
	t.Cleanup(func() { _ = node.Teardown() })
	require.Error(t, node.Execute(ctx))
	return node.Error()
}

// python3Fails defines python3 as a function that fails as CPython does for
// a missing script, naming it below dir.
func python3Fails(dir string) string {
	return `python3() { echo "python3: can't open file '` + dir + `/$1': [Errno 2] No such file or directory" >&2; return 2; }`
}

func TestDAGDirHintOfFailedStep(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the hint is for POSIX shells")
	}
	t.Parallel()

	tests := []struct {
		name string
		yaml string
	}{
		{name: "RunFolder", yaml: "steps:\n  - run: ./scripts/load.sh --all\n"},
		// A retry also sets the working directory to the folder of the run.
		{name: "WorkingDirOfRun", yaml: "working_dir: ${DAG_RUN_WORK_DIR}\nsteps:\n  - run: ./scripts/load.sh --all\n"},
		// The error names the path below the folder of the run.
		{
			name: "FullPath",
			yaml: "steps:\n  - run: |\n      " + python3Fails("$DAG_RUN_WORK_DIR") + "\n      python3 scripts/load.sh\n",
		},
		// The folder has its links resolved, and the path keeps its "./".
		{
			name: "ResolvedFullPath",
			yaml: "steps:\n  - run: |\n      " + python3Fails("$(pwd -P)") + "\n      python3 ./scripts/load.sh\n",
		},
		// Node names the path without its "./".
		{
			name: "CleanFullPath",
			yaml: "steps:\n  - run: |\n      node() { echo \"Error: Cannot find module '$PWD/${1#./}'\" >&2; return 1; }\n      node ./scripts/load.sh\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := runBesideDAG(t, tt.yaml)
			assert.Contains(t, err.Error(), "scripts/load.sh is not in the folder of the run. It is beside the DAG.\n"+
				`Write "$DAG_DIR/scripts/load.sh"`)
		})
	}
}

func TestDAGDirHintNotForOtherFailure(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the hint is for POSIX shells")
	}
	t.Parallel()

	tests := []struct {
		name  string
		yaml  string
		files []string
	}{
		// An earlier step made the file in the folder of the run.
		{name: "InRunFolder", yaml: "steps:\n  - run: cat data.txt && echo bad data.txt >&2 && exit 3\n", files: []string{"data.txt"}},
		// The error does not name the missing file.
		{name: "NotNamed", yaml: "steps:\n  - run: false data.txt\n"},
		// The error names another file that ends with the same path.
		{name: "OtherFile", yaml: "steps:\n  - run: cat /no/such/data.txt && cat data.txt\n"},
		// The step starts in another folder, where the path is missing too.
		{name: "OtherWorkingDir", yaml: "working_dir: /\nsteps:\n  - run: cat data.txt\n"},
		// The DAG_DIR of the run is not the folder of the DAG.
		{name: "OwnDAGDir", yaml: "env:\n  - DAG_DIR: /opt\nsteps:\n  - run: cat data.txt\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := runBesideDAG(t, tt.yaml, tt.files...)
			assert.NotContains(t, err.Error(), "DAG_DIR")
		})
	}
}
