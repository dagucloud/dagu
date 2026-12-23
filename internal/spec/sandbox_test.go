// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

func loadSandboxed(t *testing.T, yaml string) *ir.DAG {
	t.Helper()
	ctx := config.WithConfig(t.Context(), &config.Config{SandboxEnabled: true})
	dag, err := spec.LoadYAML(ctx, []byte(yaml))
	require.NoError(t, err)
	return dag
}

// Each step holds the whole description of its sandbox, wherever the DAG
// describes it. The DAG's own is for commands, also in handlers and foreach
// bodies.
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
	dev := &ir.Sandbox{
		Name: "dev", Image: "node:22", Exclude: []string{"node_modules", ".venv"},
		CPUs: 2, Memory: 4 << 30, Disk: 20 << 30,
	}
	tools := &ir.Sandbox{
		Name: "tools", Image: "python:3.13", Exclude: []string{"target"}, Network: []string{},
		CPUs: 4, Memory: 512 << 20, Disk: 1 << 30,
	}
	want := map[string]*ir.Sandbox{"command": dev, "named": tools, "described": tools}
	for _, step := range dag.Steps {
		require.Equal(t, want[step.ID], step.Sandbox, step.ID)
	}
	require.Equal(t, dev, dag.Steps[len(dag.Steps)-1].Foreach.Steps[0].Sandbox)
	require.Equal(t, dev, dag.HandlerOn.Exit.Sandbox)
}

func TestSandboxWarnsAboutBroadWorkingDir(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	require.NoError(t, err)
	const steps = "\nsteps:\n  - id: a\n    sandbox: { image: 'node:22' }\n    run: ls\n"
	require.Contains(t, loadSandboxed(t, "working_dir: '"+home+"'"+steps).BuildWarnings[0], "the home folder")
	require.Empty(t, loadSandboxed(t, "working_dir: '"+t.TempDir()+"'"+steps).BuildWarnings)
}
