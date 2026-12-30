// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newDAGFolder makes a folder with scripts/load.sh, sql/daily.sql, and the
// folder data, as beside a DAG.
func newDAGFolder(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, name := range []string{"scripts/load.sh", "sql/daily.sql", "data/a.csv"} {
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
		name string
		yaml string
		want []spec.PathBesideDAG
	}{
		{
			name: "Script",
			yaml: "steps:\n  - run: ./scripts/load.sh --all\n",
			want: []spec.PathBesideDAG{{Path: "scripts/load.sh", Word: "./scripts/load.sh"}},
		},
		{
			name: "SQLFile",
			yaml: "steps:\n  - run: psql -f sql/daily.sql\n",
			want: []spec.PathBesideDAG{{Path: "sql/daily.sql", Word: "sql/daily.sql"}},
		},
		{
			name: "Folder",
			yaml: "steps:\n  - run: ls data\n",
			want: []spec.PathBesideDAG{{Path: "data", Word: "data"}},
		},
		{
			name: "Quoted",
			yaml: "steps:\n  - run: sh \"./scripts/load.sh\" 'sql/daily.sql'\n",
			want: []spec.PathBesideDAG{
				{Path: "scripts/load.sh", Word: `"./scripts/load.sh"`},
				{Path: "sql/daily.sql", Word: `'sql/daily.sql'`},
			},
		},
		{
			name: "InputRedirect",
			yaml: "steps:\n  - run: psql < sql/daily.sql\n",
			want: []spec.PathBesideDAG{{Path: "sql/daily.sql", Word: "sql/daily.sql"}},
		},
		{
			name: "ScriptBlock",
			yaml: "steps:\n  - run: |\n      set -e\n      ./scripts/load.sh\n",
			want: []spec.PathBesideDAG{{Path: "scripts/load.sh", Word: "./scripts/load.sh"}},
		},
		{
			name: "List",
			yaml: "steps:\n  - run:\n      - echo start\n      - ./scripts/load.sh\n",
			want: []spec.PathBesideDAG{{Path: "scripts/load.sh", Word: "./scripts/load.sh"}},
		},
		{name: "Reference", yaml: "steps:\n  - run: sh \"$SCRIPTS/load.sh\" ${HOME}/data\n"},
		{name: "DagReference", yaml: "steps:\n  - run: cat ${context.run.id}/sql/daily.sql\n"},
		{name: "Glob", yaml: "steps:\n  - run: cat sql/*.sql\n"},
		{name: "Parent", yaml: "steps:\n  - run: cat scripts/../sql/daily.sql\n"},
		{name: "Absolute", yaml: "steps:\n  - run: cat /scripts/load.sh\n"},
		{name: "Missing", yaml: "steps:\n  - run: ./scripts/other.sh\n"},
		{name: "OutputRedirect", yaml: "steps:\n  - run: echo hi > data\n"},
		{name: "ProgramFromPath", yaml: "steps:\n  - run: data --help\n"},
		{name: "AfterCd", yaml: "steps:\n  - run: cd /opt && ./scripts/load.sh\n"},
		{name: "OtherInterpreter", yaml: "steps:\n  - run: |\n      #!/usr/bin/env python3\n      open('sql/daily.sql')\n"},
		{name: "OtherShell", yaml: "steps:\n  - run: ./scripts/load.sh\n    with:\n      shell: pwsh\n"},
		{name: "StepWorkingDir", yaml: "steps:\n  - run: ./scripts/load.sh\n    working_dir: .\n"},
		{name: "DAGWorkingDir", yaml: "working_dir: /tmp\nsteps:\n  - run: ./scripts/load.sh\n"},
		{name: "Dependencies", yaml: "steps:\n  - run: ./scripts/load.sh\n    dependencies: [sql]\n"},
		{name: "OwnDAGDir", yaml: "env:\n  - DAG_DIR: /opt\nsteps:\n  - run: ./scripts/load.sh\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(t.Context(), []byte(tt.yaml))
			require.NoError(t, err)
			assert.Equal(t, tt.want, spec.PathsBesideDAG(dag, &dag.Steps[0], dagDir, ""))
		})
	}
}

// A path that the folder of the run has, such as a file that an earlier
// step made, is not beside the DAG for the step.
func TestPathsBesideDAGInRunFolder(t *testing.T) {
	t.Parallel()
	dagDir, runDir := newDAGFolder(t), t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(runDir, "data"), 0o750))
	dag, err := spec.LoadYAML(t.Context(), []byte("steps:\n  - run: ls data sql/daily.sql\n"))
	require.NoError(t, err)

	got := spec.PathsBesideDAG(dag, &dag.Steps[0], dagDir, runDir)

	assert.Equal(t, []spec.PathBesideDAG{{Path: "sql/daily.sql", Word: "sql/daily.sql"}}, got)
}

func TestPathBesideDAGHint(t *testing.T) {
	t.Parallel()
	p := spec.PathBesideDAG{Path: "scripts/load.sh", Word: "./scripts/load.sh"}

	assert.Equal(t, `"$DAG_DIR/scripts/load.sh"`, p.Replacement())
	assert.Equal(t, "scripts/load.sh is not in the folder of the run. It is beside the DAG.\n"+
		`Write "$DAG_DIR/scripts/load.sh"`, p.Hint())
}
