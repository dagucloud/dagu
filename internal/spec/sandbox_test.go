// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

var (
	// sandboxDataDir is the data directory of Dagu while the tests load a DAG.
	sandboxDataDir = filepath.Join(os.TempDir(), "sandbox-test", "data")
	// sandboxRoot is the root folder of the volume that holds the temporary
	// directory, since "/" is not absolute on Windows.
	sandboxRoot = filepath.VolumeName(os.TempDir()) + string(filepath.Separator)
	// sandboxProject is a folder of a project, which is not broad.
	sandboxProject = filepath.Join(sandboxRoot, "srv", "shop")
)

func loadSandboxed(t *testing.T, yaml string, opts ...spec.LoadOption) *ir.DAG {
	t.Helper()
	cfg := &config.Config{}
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
	require.Equal(t, &ir.Sandbox{Name: "dev", Image: "node:22"}, dag.Sandbox)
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

// true is an object without keys, on a DAG and on a step. Without image and
// sizes, the DAG holds none, so that a named sandbox can be used as it is.
func TestSandboxWithoutImage(t *testing.T) {
	t.Parallel()

	dag := loadSandboxed(t, `
sandbox: true
steps:
  - id: inherits
    run: ls
  - id: named
    sandbox: { name: dev }
    run: ls
  - id: own
    sandbox: true
    run: ls
`)
	require.Equal(t, &ir.Sandbox{}, dag.Sandbox)
	require.True(t, dag.Steps[0].InheritsSandbox)
	require.Equal(t, &ir.Sandbox{Name: "dev"}, dag.Steps[1].Sandbox)
	require.Equal(t, &ir.Sandbox{}, dag.Steps[2].Sandbox)
}

// A size that a description of a name leaves out agrees with any other
// description of the name, and every step of the name gets the sizes that
// one of them writes. Two sizes that differ are refused.
func TestSandboxSizesOfName(t *testing.T) {
	t.Parallel()

	dag := loadSandboxed(t, `
sandbox: { name: dev, cpus: 4 }
steps:
  - id: inherits
    run: ls
  - id: memory
    sandbox: { name: dev, memory: 1GiB }
    run: ls
  - id: bare
    sandbox: { name: dev }
    run: ls
`)
	want := &ir.Sandbox{Name: "dev", CPUs: 4, Memory: 1 << 30}
	require.Equal(t, want, dag.Sandbox)
	require.Equal(t, want, dag.Steps[1].Sandbox)
	require.Equal(t, want, dag.Steps[2].Sandbox)

	cfg := &config.Config{}
	cfg.Paths.DataDir = sandboxDataDir
	_, err := spec.LoadYAML(config.WithConfig(t.Context(), cfg), []byte(`
steps:
  - sandbox: { name: dev, memory: 1GiB }
    run: ls
  - sandbox: { name: dev, memory: 2GiB }
    run: ls
`))
	require.ErrorContains(t, err, `the sandbox "dev" is described two times with different settings`)
}

// An entry of exclude is a name, or a path with no empty or . part, with ./
// in front for one at the top. The DAG keeps each as written, since the two
// forms of node_modules name different folders.
func TestSandboxExcludeEntries(t *testing.T) {
	t.Parallel()

	dag := loadSandboxed(t, `
sandbox: { exclude: [node_modules, ./node_modules, web/node_modules, .venv] }
steps:
  - run: ls
`)
	require.Equal(t, []string{"node_modules", "./node_modules", "web/node_modules", ".venv"}, dag.Sandbox.Exclude)

	cfg := &config.Config{}
	cfg.Paths.DataDir = sandboxDataDir
	for _, entry := range []string{"node_modules/", "web//node_modules", "web/./node_modules", "././build", ".//node_modules"} {
		_, err := spec.LoadYAML(config.WithConfig(t.Context(), cfg), []byte("sandbox: { exclude: [\""+entry+"\"] }\nsteps:\n  - run: ls\n"))
		require.ErrorContains(t, err, `"`+entry+`": must be a name, such as node_modules, or a path, such as ./build or web/node_modules, with no empty or . part and no slash at the end`)
	}
}

// image and name take references as container.image does: a step output that
// image reads orders the step after the step that sets it, also a step that
// names the sandbox. A name with a reference is checked once it resolves.
func TestSandboxReferences(t *testing.T) {
	t.Parallel()

	dag := loadSandboxed(t, `
params:
  - env: ci
steps:
  - id: tag
    run: echo v=22 >> "$DAGU_OUTPUT_FILE"
    outputs: [{ name: v }]
  - id: described
    sandbox: { name: dev, image: "node:${steps.tag.outputs.v}" }
    run: ls
  - id: named
    sandbox: dev
    run: ls
  - id: unchecked
    sandbox: { name: "Dev_${params.env}", image: node:22 }
    run: ls
`)
	require.Equal(t, []ir.InferredDependency{{Step: "tag", Field: "steps[1].sandbox.image"}}, dag.Steps[1].InferredDepends)
	require.Equal(t, []ir.InferredDependency{{Step: "tag", Field: "steps[2].sandbox.image"}}, dag.Steps[2].InferredDepends)
	require.Equal(t, "Dev_${params.env}", dag.Steps[3].Sandbox.Name)
}

// setup is literal and kept as written: a reference in it is for the shell
// of the sandbox, and orders no step. A setup without a command is refused,
// and the error says to remove the key.
func TestSandboxSetup(t *testing.T) {
	t.Parallel()

	dag := loadSandboxed(t, `
steps:
  - id: tag
    run: echo v=22 >> "$DAGU_OUTPUT_FILE"
    outputs: [{ name: v }]
  - id: own
    sandbox:
      setup: |
        apk add git
        echo "$HOME ${steps.tag.outputs.v}"
    run: ls
`)
	require.Equal(t, "apk add git\necho \"$HOME ${steps.tag.outputs.v}\"\n", dag.Steps[1].Sandbox.Setup)
	require.Empty(t, dag.Steps[1].InferredDepends)

	cfg := &config.Config{}
	cfg.Paths.DataDir = sandboxDataDir
	ctx := config.WithConfig(t.Context(), cfg)
	for _, setup := range []string{`""`, `"  \n"`, ``} {
		_, err := spec.LoadYAML(ctx, []byte("steps:\n  - id: own\n    sandbox: { setup: "+setup+" }\n    run: ls\n"))
		require.ErrorContains(t, err, "field 'sandbox.setup': is empty; remove the key", setup)
	}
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

// The working directory of a sandboxed step is resolved as the run resolves
// it before the warning compares it.
func TestSandboxWarnsAboutBroadWorkingDir(t *testing.T) {
	t.Parallel()

	home, err := os.UserHomeDir()
	require.NoError(t, err)
	// The variable that os.UserHomeDir reads.
	homeVariable := "$HOME"
	if runtime.GOOS == "windows" {
		homeVariable = "$USERPROFILE"
	}
	for _, tc := range []struct {
		name, dagDir, stepDir, warning string
	}{
		{"root", sandboxRoot, ".", "is the root folder"},
		{"home", home, "./", "is the home folder"},
		{"home variable", homeVariable, "", "is the home folder"},
		{"data dir", filepath.Dir(sandboxDataDir), "", "holds the data directory of Dagu"},
		{"project", sandboxProject, "./web", ""},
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

// A working directory that leads to a broad folder through a symbolic link
// shares that folder, and gets the warning too.
func TestSandboxWarnsThroughLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a symbolic link needs a privilege on Windows")
	}
	t.Parallel()

	home, err := os.UserHomeDir()
	require.NoError(t, err)
	dir := t.TempDir()
	for name, warning := range map[string]string{home: "is the home folder", "/": "is the root folder"} {
		link := filepath.Join(dir, filepath.Base(name)+"-link")
		require.NoError(t, os.Symlink(name, link))

		dag := loadSandboxed(t, sandboxedSteps(link, ""))
		require.Len(t, dag.BuildWarnings, 1)
		require.Contains(t, dag.BuildWarnings[0], warning)
	}
}

// A relative working directory of a step is below the working directory of
// the DAG, not of the process that loads it.
func TestSandboxWarningIgnoresCurrentDir(t *testing.T) {
	home, err := os.UserHomeDir()
	require.NoError(t, err)
	t.Chdir(home)
	require.Empty(t, loadSandboxed(t, sandboxedSteps(sandboxProject, ".")).BuildWarnings)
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

// The sandbox of the DAG is the default of an agent.run step, which can also
// have its own, unless every agent of the step runs on another host.
func TestSandboxAgentRun(t *testing.T) {
	t.Parallel()

	dag := loadSandboxed(t, `
harnesses:
  remote: { protocol: acp, transport: websocket, url: "wss://agent.example.com/acp", cwd: /work }
sandbox: { name: dev }
steps:
  - id: inherits
    action: agent.run
    with: { provider: claude, connection: anthropic-main, model: claude-sonnet-4-6, prompt: Review. }
  - id: own
    sandbox: { name: tools }
    action: agent.run
    with: { provider: claude, connection: anthropic-main, model: claude-sonnet-4-6, prompt: Review. }
  - id: remote
    action: agent.run
    with: { provider: remote, prompt: Review. }
`)
	require.True(t, dag.Steps[0].InheritsSandbox)
	require.Equal(t, "tools", dag.Steps[1].Sandbox.Name)
	require.False(t, dag.Steps[2].Sandboxed())
}

// An entry of harnesses named opencode replaces the built-in CLI, so managed
// is an option of the entry, and the step can have a sandbox.
func TestSandboxHarnessNamedOpenCode(t *testing.T) {
	t.Parallel()

	dag := loadSandboxed(t, `
harnesses:
  opencode: { binary: my-opencode }
steps:
  - id: a
    sandbox: { image: "node:22" }
    action: harness.run
    with: { provider: opencode, managed: true, prompt: Fix it. }
`)
	require.Equal(t, "node:22", dag.Steps[0].Sandbox.Image)
}

// A run of a DAG uses the sandbox consumer when one of its steps runs in a
// sandbox: a step, a step of a foreach body, a handler, or a step that the
// sandbox of the DAG takes, also in a local DAG, which can run in the process
// of its caller. A sandbox of the DAG that no step takes, and a step that
// sets sandbox: false, use none. The snapshot of a run uses the same.
func TestSandboxConsumer(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		yaml string
		want bool
	}{
		"step": {yaml: `
steps:
  - sandbox: true
    run: ls
`, want: true},
		"foreach body": {yaml: `
steps:
  - id: each
    foreach:
      items: [a]
      steps:
        - sandbox: { name: dev }
          run: ls
`, want: true},
		"handler": {yaml: `
steps:
  - run: ls
handler_on:
  exit:
    sandbox: true
    run: ls
`, want: true},
		"sandbox of the DAG": {yaml: `
sandbox: { name: dev }
steps:
  - run: ls
`, want: true},
		"local DAG": {yaml: `
steps:
  - action: dag.run
    with: { dag: child }
---
name: child
steps:
  - sandbox: true
    run: ls
`, want: true},
		"sandbox of the DAG that no step takes": {yaml: `
sandbox: true
steps:
  - action: http.request
    with: { method: GET, url: "https://example.com" }
`},
		"sandbox false": {yaml: `
sandbox: true
steps:
  - sandbox: false
    run: ls
`},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dag := loadSandboxed(t, tt.yaml)
			require.Equal(t, tt.want, slices.Contains(spec.ConnectionConsumers(dag), spec.ConnectionConsumerSandbox))

			data, err := json.Marshal(dag)
			require.NoError(t, err)
			var snapshot ir.DAG
			require.NoError(t, json.Unmarshal(data, &snapshot))
			require.Equal(t, tt.want, slices.Contains(spec.ConnectionConsumers(&snapshot), spec.ConnectionConsumerSandbox), "snapshot")
		})
	}
}

// A new harness.run step gets the sandbox named after its DAG, which the DAG
// then loads with: an object, also where another step describes the name
// alike, the name where another step describes it with other settings,
// through a merge key too, and true where the name of the DAG gives no name
// of a sandbox. It gets none in a DAG with a sandbox, none where the DAG or
// its base config keeps it from running in one, and none where an attempt
// runs a program whose build Dagu does not know, which a new sandbox lacks.
func TestNewStepSandboxes(t *testing.T) {
	t.Parallel()

	const newStep = `
  - id: new
    action: harness.run
    with: { prompt: TODO, provider: claude }`
	tests := map[string]struct {
		yaml string
		base string
		want any
	}{
		"named after the DAG": {
			yaml: "name: Daily-report\nsteps:\n  - run: make",
			want: map[string]any{"name": "daily-report"},
		},
		"described alike": {
			yaml: "name: daily-report\nsteps:\n  - run: make\n    sandbox: { name: daily-report }",
			want: map[string]any{"name": "daily-report"},
		},
		"described with other settings": {
			yaml: "name: daily-report\nsteps:\n  - run: make\n    sandbox: { name: daily-report, image: \"python:3.13\" }",
			want: "daily-report",
		},
		"described through a merge key": {
			yaml: "name: daily-report\nsteps:\n  - <<: { sandbox: { name: daily-report, image: \"python:3.13\" } }\n    run: make",
			want: "daily-report",
		},
		// The sizes that the new step leaves out agree.
		"described with sizes in a handler": {
			yaml: "name: daily-report\nhandler_on:\n  exit:\n    run: make\n    sandbox: { name: daily-report, memory: 1GiB }\n" +
				"steps:\n  - run: make",
			want: map[string]any{"name": "daily-report"},
		},
		"a name without letters": {
			yaml: "name: __\nsteps:\n  - run: make",
			want: true,
		},
		"a name with other characters": {
			yaml: "name: _Weekly__report.v2_\nsteps:\n  - run: make",
			want: map[string]any{"name": "weekly-report-v2"},
		},
		"sandbox of the DAG": {
			yaml: "name: daily-report\nsandbox: { name: dev }\nsteps:\n  - run: make",
		},
		"container of the DAG": {
			yaml: "name: daily-report\ncontainer: { image: alpine }\nsteps:\n  - run: make",
		},
		"container of the base config": {
			yaml: "name: daily-report\nsteps:\n  - run: make",
			base: "container: { image: alpine }\n",
		},
		"ACP fallback": {
			yaml: "name: daily-report\nharnesses:\n  myacp: { binary: my-acp-agent, protocol: acp }\n" +
				"harness:\n  provider: codex\n  fallback: [{ provider: myacp }]\nsteps:\n  - run: make",
		},
		"ACP fallback of the base config": {
			yaml: "name: daily-report\nsteps:\n  - run: make",
			base: "harnesses:\n  myacp: { binary: my-acp-agent, protocol: acp }\n" +
				"harness:\n  provider: codex\n  fallback: [{ provider: myacp }]\n",
		},
		"provider redefined as a remote agent": {
			yaml: "name: daily-report\nharnesses:\n  claude: { protocol: acp, transport: websocket, url: \"wss://agent.example/acp\", cwd: /work }\nsteps:\n  - run: make",
		},
		"provider redefined with its own program": {
			yaml: "name: daily-report\nharnesses:\n  claude: { binary: claude, prefix_args: [--verbose] }\nsteps:\n  - run: make",
			want: map[string]any{"name": "daily-report"},
		},
		"provider redefined as a wrapper": {
			yaml: "name: daily-report\nharnesses:\n  claude: { binary: claude-wrapper }\nsteps:\n  - run: make",
		},
		"provider redefined as a path in the base config": {
			yaml: "name: daily-report\nsteps:\n  - run: make",
			base: "harnesses:\n  claude: { binary: /opt/wrapper/claude }\n",
		},
		"fallback without a build": {
			yaml: "name: daily-report\nharness:\n  provider: codex\n  fallback: [{ provider: gemini }]\nsteps:\n  - run: make",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var opts []spec.LoadOption
			if tt.base != "" {
				opts = append(opts, spec.WithBaseConfigContent([]byte(tt.base)))
			}
			got := spec.NewStepSandboxes(loadSandboxed(t, tt.yaml, opts...))
			if tt.want == nil {
				require.Nil(t, got)
				return
			}
			require.Len(t, got, 1)
			require.Equal(t, tt.want, got["harness.run"].Value)

			// The DAG with the new step and its value loads, and the step
			// runs in the sandbox that the answer gives.
			written, err := json.Marshal(tt.want)
			require.NoError(t, err)
			dag := loadSandboxed(t, tt.yaml+newStep+"\n    sandbox: "+string(written), opts...)
			added := dag.Steps[slices.IndexFunc(dag.Steps, func(s ir.Step) bool { return s.ID == "new" })]
			require.NotNil(t, added.Sandbox)
			require.Equal(t, got["harness.run"].Sandbox, *added.Sandbox)
		})
	}
}
