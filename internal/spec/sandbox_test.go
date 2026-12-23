// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// sandboxDataDir is the data directory of Dagu while the tests load a DAG.
var sandboxDataDir = filepath.Join(os.TempDir(), "sandbox-test", "data")

func loadSandboxed(t *testing.T, yaml string, opts ...spec.LoadOption) *ir.DAG {
	t.Helper()
	cfg := &config.Config{SandboxEnabled: true}
	cfg.Paths.DataDir = sandboxDataDir
	dag, err := spec.LoadYAML(config.WithConfig(t.Context(), cfg), []byte(yaml), opts...)
	require.NoError(t, err)
	return dag
}

// The DAG holds its sandbox, which a command step without the key runs in,
// also in a handler and a foreach body. A step that names a sandbox holds its
// whole description, wherever the DAG describes it.
func TestSandboxOfSteps(t *testing.T) {
	t.Parallel()

	dag := loadSandboxed(t, `
sandbox: { name: dev, image: "node:22" }
steps:
  - id: command
    run: ls
  - id: named
    sandbox: tools
    run: ls
  - id: described
    sandbox: { name: tools, image: "python:3.13", network: [], cpus: 4, memory: 512MiB, disk: 1GiB, exclude: [target] }
    run: ls
  - id: host
    sandbox: false
    run: ls
  - id: request
    action: http.request
    with: { method: GET, url: "https://example.com" }
  - id: each
    foreach:
      items: [a]
      steps:
        - id: body
          run: ls
handler_on:
  exit:
    run: ls
`)
	require.Equal(t, &ir.Sandbox{
		Name: "dev", Image: "node:22", Exclude: []string{"node_modules", ".venv"},
		CPUs: 2, Memory: 4 << 30, Disk: 20 << 30,
	}, dag.Sandbox)
	tools := &ir.Sandbox{
		Name: "tools", Image: "python:3.13", Exclude: []string{"target"}, Network: []string{},
		CPUs: 4, Memory: 512 << 20, Disk: 1 << 30,
	}
	own := map[string]*ir.Sandbox{"named": tools, "described": tools}
	inherits := map[string]bool{"command": true}
	for _, step := range dag.Steps {
		require.Equal(t, own[step.ID], step.Sandbox, step.ID)
		require.Equal(t, inherits[step.ID], step.InheritsSandbox, step.ID)
	}
	require.True(t, dag.Steps[len(dag.Steps)-1].Foreach.Steps[0].InheritsSandbox)
	require.True(t, dag.HandlerOn.Exit.InheritsSandbox)
}

// A template of actions or step_types sets sandbox as the step that it
// expands would, also a template of the base config.
func TestSandboxFromTemplate(t *testing.T) {
	t.Parallel()

	dag := loadSandboxed(t, `
sandbox: { image: "node:22" }
steps:
  - id: host
    action: on-host
  - id: own
    type: own
`, spec.WithBaseConfigContent([]byte(`
actions:
  on-host:
    input_schema: { type: object }
    template: { run: ls, sandbox: false }
step_types:
  own:
    type: command
    input_schema: { type: object }
    template: { run: ls, sandbox: { image: "python:3.13" } }
`)))
	require.False(t, dag.Steps[0].Sandboxed())
	require.Equal(t, "python:3.13", dag.Steps[1].Sandbox.Image)
	require.False(t, dag.Steps[1].InheritsSandbox)
}

// A load that evaluates env, as the load of a run does, checks env as the DAG
// and its base config write it. Evaluation replaces a reference with the
// value that it reads: here the payload of a webhook run and a variable that
// Dagu sets for a step that starts the run.
func TestSandboxEnvAsWritten(t *testing.T) {
	t.Setenv(runenv.EnvKeyTraceParent, "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	ctx := config.WithConfig(t.Context(), &config.Config{SandboxEnabled: true})
	const steps = `
steps:
  - id: a
    sandbox: { image: "${IMG}" }
    run: ls
`
	_, err := spec.LoadYAML(ctx, []byte(`env: [{ IMG: "${WEBHOOK_PAYLOAD}" }]`+steps),
		spec.WithParams("WEBHOOK_PAYLOAD=node:22"))
	require.ErrorContains(t, err, `"${IMG}" refers to IMG, whose value in env refers to WEBHOOK_PAYLOAD, a variable that Dagu sets or reserves`)

	_, err = spec.LoadYAML(ctx, []byte(steps),
		spec.WithBaseConfigContent([]byte(`env: [{ IMG: "node:${TRACEPARENT}" }]`)))
	require.ErrorContains(t, err, `"${IMG}" refers to IMG, whose value in env refers to TRACEPARENT, a variable that Dagu sets or reserves`)
}

// The working directory of a sandboxed step is resolved as the run resolves
// it before the warning compares it.
func TestSandboxWarnsAboutBroadWorkingDir(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	require.NoError(t, err)
	for _, tc := range []struct {
		name, dagDir, stepDir, warning string
	}{
		{"root", "/", ".", "is the root folder"},
		{"home", home, "./", "is the home folder"},
		{"home variable", "$HOME", "", "is the home folder"},
		{"data dir", filepath.Dir(sandboxDataDir), "", "holds the data directory of Dagu"},
		{"project", "/srv/shop", "./web", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag := loadSandboxed(t, sandboxedSteps(tc.dagDir, tc.stepDir))
			if tc.warning == "" {
				require.Empty(t, dag.BuildWarnings)
				return
			}
			require.Len(t, dag.BuildWarnings, 1)
			require.Contains(t, dag.BuildWarnings[0], tc.warning)
		})
	}
}

// A relative working directory of a step is below the working directory of
// the DAG, not of the process that loads it.
func TestSandboxWarningIgnoresCurrentDir(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	t.Chdir(home)
	require.Empty(t, loadSandboxed(t, sandboxedSteps("/srv/shop", ".")).BuildWarnings)
}

// sandboxedSteps returns a DAG with two sandboxed steps in stepDir, below
// dagDir.
func sandboxedSteps(dagDir, stepDir string) string {
	yaml := "working_dir: '" + dagDir + "'\nsandbox: { image: 'node:22' }\nsteps:\n"
	for _, id := range []string{"a", "b"} {
		yaml += "  - id: " + id + "\n    run: ls\n"
		if stepDir != "" {
			yaml += "    working_dir: '" + stepDir + "'\n"
		}
	}
	return yaml
}
