// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newDAGFolder makes a folder with scripts/load.sh, sql/daily.sql, and the
// folders data and build, as beside a DAG.
func newDAGFolder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"scripts/load.sh", "sql/daily.sql", "data/a.csv", "build/app.js"} {
		path := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, nil, 0o600))
	}
	return dir
}

func TestPathsBesideDAG(t *testing.T) {
	t.Parallel()
	dagDir := newDAGFolder(t)

	tests := []struct {
		name     string
		yaml     string
		onWorker bool
		want     []spec.PathBesideDAG
	}{
		{
			name: "Script",
			yaml: "steps:\n  - run: ./scripts/load.sh --all\n",
			want: []spec.PathBesideDAG{{Path: "./scripts/load.sh"}},
		},
		{
			name: "SQLFile",
			yaml: "steps:\n  - run: psql -f sql/daily.sql\n",
			want: []spec.PathBesideDAG{{Path: "sql/daily.sql"}},
		},
		{
			name: "Folder",
			yaml: "steps:\n  - run: ls ./data\n",
			want: []spec.PathBesideDAG{{Path: "./data"}},
		},
		{
			name: "InputRedirect",
			yaml: "steps:\n  - run: psql < sql/daily.sql\n",
			want: []spec.PathBesideDAG{{Path: "sql/daily.sql"}},
		},
		{
			name: "ScriptBlock",
			yaml: "steps:\n  - run: |\n      set -e\n      ./scripts/load.sh\n",
			want: []spec.PathBesideDAG{{Path: "./scripts/load.sh"}},
		},
		{
			name: "List",
			yaml: "steps:\n  - run:\n      - echo start\n      - ./scripts/load.sh\n",
			want: []spec.PathBesideDAG{{Path: "./scripts/load.sh"}},
		},
		{
			name: "Sandbox",
			yaml: "steps:\n  - run: ./scripts/load.sh\n    sandbox: { name: dev }\n",
			want: []spec.PathBesideDAG{{Path: "./scripts/load.sh", NeedsCopies: true}},
		},
		{
			name:     "Worker",
			yaml:     "steps:\n  - run: ./scripts/load.sh\n",
			onWorker: true,
			want:     []spec.PathBesideDAG{{Path: "./scripts/load.sh", NeedsCopies: true}},
		},
		{
			name: "OutputArgument",
			yaml: "steps:\n  - run: sort -o sql/daily.sql data/a.csv\n",
			want: []spec.PathBesideDAG{{Path: "data/a.csv"}},
		},
		{
			name: "GroupedOutputArgument",
			yaml: "steps:\n  - run: sort -uo sql/daily.sql data/a.csv\n",
			want: []spec.PathBesideDAG{{Path: "data/a.csv"}},
		},
		{
			name: "LongOutputArgument",
			yaml: "steps:\n  - run: sort --output sql/daily.sql data/a.csv\n",
			want: []spec.PathBesideDAG{{Path: "data/a.csv"}},
		},
		{
			name: "Wrapper",
			yaml: "steps:\n  - run: timeout 60 ./scripts/load.sh\n",
			want: []spec.PathBesideDAG{{Path: "./scripts/load.sh"}},
		},
		{name: "WordWithoutExtension", yaml: "steps:\n  - run: npm run build\n"},
		{name: "Writer", yaml: "steps:\n  - run: cp input.csv sql/daily.sql\n"},
		{name: "WrappedWriter", yaml: "steps:\n  - run: env rm -f sql/daily.sql\n"},
		{name: "Find", yaml: "steps:\n  - run: find ./data -delete\n"},
		{name: "Quoted", yaml: "steps:\n  - run: sh \"./scripts/load.sh\" 'sql/daily.sql'\n"},
		{name: "Reference", yaml: "steps:\n  - run: sh \"$SCRIPTS/load.sh\" ${HOME}/data\n"},
		{name: "DagReference", yaml: "steps:\n  - run: cat ${context.run.id}/sql/daily.sql\n"},
		{name: "Glob", yaml: "steps:\n  - run: cat sql/*.sql\n"},
		{name: "Parent", yaml: "steps:\n  - run: cat scripts/../sql/daily.sql\n"},
		{name: "Absolute", yaml: "steps:\n  - run: cat /scripts/load.sh\n"},
		{name: "Missing", yaml: "steps:\n  - run: ./scripts/other.sh\n"},
		{name: "OutputRedirect", yaml: "steps:\n  - run: echo hi > sql/daily.sql\n"},
		{name: "ProgramFromPath", yaml: "steps:\n  - run: data --help\n"},
		{name: "AfterCd", yaml: "steps:\n  - run: cd /opt && ./scripts/load.sh\n"},
		{name: "OtherInterpreter", yaml: "steps:\n  - run: |\n      #!/usr/bin/env python3\n      open('sql/daily.sql')\n"},
		{name: "OtherShell", yaml: "steps:\n  - run: ./scripts/load.sh\n    with:\n      shell: pwsh\n"},
		{name: "StepWorkingDir", yaml: "steps:\n  - run: ./scripts/load.sh\n    working_dir: .\n"},
		{name: "DAGWorkingDir", yaml: "working_dir: /tmp\nsteps:\n  - run: ./scripts/load.sh\n"},
		{name: "Dependencies", yaml: "steps:\n  - run: ./scripts/load.sh\n    dependencies: [sql]\n"},
		{name: "OwnDAGDir", yaml: "env:\n  - DAG_DIR: /opt\nsteps:\n  - run: ./scripts/load.sh\n"},
		{name: "StepDAGDir", yaml: "steps:\n  - run: ./scripts/load.sh\n    env:\n      - DAG_DIR: /opt\n"},
		{
			name: "ForeachDAGDir",
			yaml: "steps:\n  - id: each\n    env:\n      - DAG_DIR: /opt\n    foreach:\n      items: [a]\n" +
				"      steps:\n        - id: body\n          run: ./scripts/load.sh\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// The commands are read in the syntax of sh, on any host.
			dag, err := spec.LoadYAML(t.Context(), []byte("shell: sh\n"+tt.yaml))
			require.NoError(t, err)
			pathsOf := spec.PathsBesideDAG(dag, dagDir, "", tt.onWorker)
			var got []spec.PathBesideDAG
			dag.WalkSteps(func(step *ir.Step, foreach []*ir.Step) {
				got = append(got, pathsOf(step, foreach)...)
			})
			assert.Equal(t, tt.want, got)
		})
	}
}

// A path that the folder of the run has, such as a file that an earlier
// step made, is not beside the DAG for the step.
func TestPathsBesideDAGInRunFolder(t *testing.T) {
	t.Parallel()
	dagDir, runDir := newDAGFolder(t), t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(runDir, "data"), 0o750))
	dag, err := spec.LoadYAML(t.Context(), []byte("shell: sh\nsteps:\n  - run: ls ./data sql/daily.sql\n"))
	require.NoError(t, err)

	got := spec.PathsBesideDAG(dag, dagDir, runDir, false)(&dag.Steps[0], nil)

	assert.Equal(t, []spec.PathBesideDAG{{Path: "sql/daily.sql"}}, got)
}

func TestDAGDirAccessWarning(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{
			// The root of the DAG names DAG_DIR for every step.
			name: "RootEnv",
			yaml: "env:\n  - SCRIPTS: ${DAG_DIR}/scripts\nsteps:\n" +
				"  - id: box\n    sandbox: { name: dev }\n    run: sh \"$SCRIPTS/load.sh\"\n",
			want: `step "box" uses DAG_DIR, but its sandbox does not have the folder of the DAG.` +
				"\nName the files that the DAG needs, such as: dependencies: [scripts]",
		},
		{
			// A DAG of the file copies the files for the whole run.
			name: "LocalDAGDependencies",
			yaml: "steps:\n  - id: box\n    sandbox: { name: dev }\n    run: sh \"$DAG_DIR/scripts/load.sh\"\n" +
				"---\nname: child\nsteps:\n  - run: echo hi\n    dependencies: [scripts]\n",
		},
		{
			// A sandboxed step that does not read DAG_DIR runs as without it.
			name: "OtherStep",
			yaml: "steps:\n  - id: load\n    run: sh \"$DAG_DIR/load.sh\"\n" +
				"  - id: box\n    sandbox: { name: dev }\n    run: echo hi\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(t.Context(), []byte(tt.yaml))
			require.NoError(t, err)
			assert.Equal(t, tt.want, spec.DAGDirAccessWarning(dag, false))
		})
	}
}
