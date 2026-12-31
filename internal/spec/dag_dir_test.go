// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"testing"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReferencesDAGDir(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		yaml string
		want bool
	}{
		{
			name: "Variable",
			yaml: `steps:
  - run: sh "$DAG_DIR/scripts/load.sh" > out.csv
`,
			want: true,
		},
		{
			name: "Braces",
			yaml: `steps:
  - run: cat "${DAG_DIR}/sql/daily.sql"
`,
			want: true,
		},
		{
			name: "SingleQuotes",
			yaml: `steps:
  - run: sh -c 'cat "$DAG_DIR/a.txt"'
`,
			want: true,
		},
		{
			name: "CommentOfScript",
			yaml: `steps:
  - run: |
      # The files are in $DAG_DIR.
      echo done
`,
			want: true,
		},
		{
			name: "PowerShell",
			yaml: `steps:
  - run: Get-Content "$env:DAG_DIR\a.txt"
`,
			want: true,
		},
		{
			name: "Cmd",
			yaml: `steps:
  - run: type "%DAG_DIR%\a.txt"
`,
			want: true,
		},
		{
			name: "Python",
			yaml: `steps:
  - run: python3 -c 'import os; print(os.environ["DAG_DIR"])'
`,
			want: true,
		},
		{
			name: "Handler",
			yaml: `handler_on:
  failure:
    run: sh "$DAG_DIR/notify.sh"
steps:
  - run: echo hello
`,
			want: true,
		},
		{
			name: "ContextPath",
			yaml: `steps:
  - run: echo hello
    working_dir: ${context.paths.dag_dir}/data
`,
			want: true,
		},
		{
			name: "OtherVariable",
			yaml: `steps:
  - run: echo "$DAG_DIRECTORY" "$MY_DAG_DIR"
`,
			want: false,
		},
		{
			name: "CommentOfYAML",
			yaml: `# Reads nothing from $DAG_DIR.
steps:
  - run: echo hello
`,
			want: false,
		},
		{
			name: "OwnEnv",
			yaml: `env:
  - DAG_DIR: /opt/etl
steps:
  - run: sh "$DAG_DIR/load.sh"
`,
			want: false,
		},
		{
			name: "OwnEnvAndContextPath",
			yaml: `env:
  - DAG_DIR: /opt/etl
steps:
  - run: sh "${context.paths.dag_dir}/load.sh"
`,
			want: true,
		},
		{
			name: "OwnStepEnv",
			yaml: `steps:
  - run: sh "$DAG_DIR/load.sh"
    env:
      - DAG_DIR: /opt/etl
`,
			want: false,
		},
		{
			name: "OwnEnvOfOtherStep",
			yaml: `steps:
  - run: sh "$DAG_DIR/load.sh"
  - run: echo "$DAG_DIR"
    env:
      - DAG_DIR: /opt/etl
`,
			want: true,
		},
		{
			// An output exists only once its step has run.
			name: "OutputOfOtherStep",
			yaml: `steps:
  - run: echo /opt/etl
    output: DAG_DIR
  - run: sh "$DAG_DIR/load.sh"
`,
			want: true,
		},
		{
			name: "OutputName",
			yaml: `steps:
  - run: echo /opt/etl
    output: DAG_DIR
`,
			want: false,
		},
		{
			name: "OwnParam",
			yaml: `params:
  - DAG_DIR: /opt/etl
steps:
  - run: sh "$DAG_DIR/load.sh"
`,
			want: false,
		},
		{
			name: "OwnSecret",
			yaml: `secrets:
  - name: DAG_DIR
    provider: env
    key: ETL_DIR
steps:
  - run: sh "$DAG_DIR/load.sh"
`,
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(t.Context(), []byte(tt.yaml))
			require.NoError(t, err)
			assert.Equal(t, tt.want, spec.ReferencesDAGDir(dag))
		})
	}
}

// A step reads the DAG_DIR of Dagu when its own text names it, or the root of
// the DAG does, which every step reads. A DAG_DIR of the user in the run, or
// in env of a step or of the foreach step around it, leaves only
// ${context.paths.dag_dir}.
func TestStepsReadingDAGDir(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		yaml string
		own  bool
		want []string
	}{
		{
			name: "Steps",
			yaml: `steps:
  - id: load
    run: sh "$DAG_DIR/scripts/load.sh"
  - id: report
    run: cat "${context.paths.dag_dir}/sql/daily.sql"
  - id: other
    run: echo done
`,
			want: []string{"load", "report"},
		},
		{
			name: "ValueOfUser",
			yaml: `steps:
  - id: load
    run: sh "$DAG_DIR/scripts/load.sh"
  - id: report
    run: cat "${context.paths.dag_dir}/sql/daily.sql"
`,
			own:  true,
			want: []string{"report"},
		},
		{
			name: "RootEnv",
			yaml: `env:
  - SCRIPTS: ${DAG_DIR}/scripts
steps:
  - id: load
    run: sh "$SCRIPTS/load.sh"
  - id: other
    run: echo done
`,
			want: []string{"load", "other"},
		},
		{
			name: "ForeachEnv",
			yaml: `steps:
  - id: each
    env:
      - DAG_DIR: /opt/etl
    foreach:
      items: [a]
      steps:
        - id: body
          run: sh "$DAG_DIR/load.sh"
`,
			want: nil,
		},
		{
			name: "ContainerEnv",
			yaml: `container:
  image: alpine
  env:
    - DAG_DIR: /app
steps:
  - id: ready
    run: echo ready
  - id: load
    run: sh "$DAG_DIR/load.sh"
`,
			want: nil,
		},
		{
			name: "StepContainerEnv",
			yaml: `steps:
  - id: inside
    container:
      image: alpine
      env:
        - DAG_DIR: /app
    run: sh "$DAG_DIR/load.sh"
  - id: outside
    run: sh "$DAG_DIR/load.sh"
`,
			want: []string{"outside"},
		},
		{
			name: "ContainerEnvOfDagu",
			yaml: `container:
  image: alpine
  env:
    - DAG_DIR: ${context.paths.dag_dir}/app
steps:
  - id: ready
    run: echo ready
`,
			want: []string{"ready"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(t.Context(), []byte(tt.yaml))
			require.NoError(t, err)
			var names []string
			for _, step := range spec.StepsReadingDAGDir(dag, tt.own) {
				names = append(names, step.Name)
			}
			assert.Equal(t, tt.want, names)
		})
	}
}

// A DAG in the file of its parent is checked in its own run, so the parent
// does not name the variable for it.
func TestReferencesDAGDirLocalDAG(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(`steps:
  - call: child
---
name: child
steps:
  - run: sh "$DAG_DIR/load.sh"
`))
	require.NoError(t, err)

	assert.False(t, spec.ReferencesDAGDir(dag))
	child, ok := dag.LocalDAG("child")
	require.True(t, ok)
	assert.True(t, spec.ReferencesDAGDir(child))
}

func TestReferencesDAGDirWithoutYAML(t *testing.T) {
	t.Parallel()

	assert.False(t, spec.ReferencesDAGDir(nil))
	assert.False(t, spec.ReferencesDAGDir(&ir.DAG{Name: "inline"}))
}
