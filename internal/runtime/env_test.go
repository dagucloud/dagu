// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package runtime_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	goruntime "runtime"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/runenv"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runctx"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/dagucloud/dagu/v2/internal/tools"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestDAGShell tests the DAGShell function for DAG-level shell evaluation
func TestDAGShell(t *testing.T) {
	t.Run("ReturnsDAGShellWhenSet", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Shell:     "/bin/bash",
			ShellArgs: []string{"-c"},
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		result := runtime.DAGShell(ctx)
		assert.Equal(t, []string{"/bin/bash", "-c"}, result)
	})

	t.Run("ExpandsEnvVarsInShell", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Env:   []string{"TEST_SHELL=/bin/zsh"},
			Shell: "$TEST_SHELL",
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		result := runtime.DAGShell(ctx)
		assert.Equal(t, []string{"/bin/zsh"}, result)
	})

	t.Run("ExpandsEnvVarsInShellArgs", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Env:       []string{"TEST_SHELL_ARG=-c"},
			Shell:     "/bin/bash",
			ShellArgs: []string{"$TEST_SHELL_ARG"},
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		result := runtime.DAGShell(ctx)
		assert.Equal(t, []string{"/bin/bash", "-c"}, result)
	})

	t.Run("ExpandsConstRefsInShellAndArgs", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Consts:    map[string]any{"shell": "/bin/bash", "arg": "-c"},
			Shell:     "${consts.shell}",
			ShellArgs: []string{"${consts.arg}"},
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		result := runtime.DAGShell(ctx)
		assert.Equal(t, []string{"/bin/bash", "-c"}, result)
	})

	t.Run("UsesDAGEnvForExpansion", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Env:   []string{"MY_SHELL=/usr/bin/fish"},
			Shell: "$MY_SHELL",
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		result := runtime.DAGShell(ctx)
		assert.Equal(t, []string{"/usr/bin/fish"}, result)
	})

	t.Run("ReturnsDefaultShellWhenDAGShellEmpty", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Shell: "", // Empty shell
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		result := runtime.DAGShell(ctx)
		assert.NotEmpty(t, result, "should return default shell when DAG shell is empty")
	})

	t.Run("ReturnsDefaultShellWhenNoDAG", func(t *testing.T) {
		t.Parallel()
		// Context without DAG - should return default shell
		ctx := context.Background()
		result := runtime.DAGShell(ctx)
		// May be empty or not depending on system
		_ = result
	})
}

func TestResolveDAGShellResolvesParams(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Shell:     "/bin/sh",
		ShellArgs: []string{"${params.shell_arg}"},
		ParamDefs: []ir.ParamDef{{
			Name: "shell_arg",
			Type: ir.ParamDefTypeString,
		}},
		Params: []string{"shell_arg=-c"},
	}
	ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")

	got, err := runtime.ResolveDAGShell(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"/bin/sh", "-c"}, got)
}

func TestResolveDAGShellPreservesMissingParam(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Shell:     "/bin/sh",
		ShellArgs: []string{"${params.shell_arg}"},
		ParamDefs: []ir.ParamDef{{
			Name: "shell_arg",
			Type: ir.ParamDefTypeString,
		}},
	}
	ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")

	got, err := runtime.ResolveDAGShell(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"/bin/sh", "${params.shell_arg}"}, got)
}

// TestEnvShell tests the Env.Shell method
func TestEnvShell(t *testing.T) {
	t.Run("StepShellTakesPrecedence", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Shell:     "/bin/bash",
			ShellArgs: []string{"-c"},
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		step := ir.Step{
			Name:      "test-step",
			Shell:     "/bin/zsh",
			ShellArgs: []string{"-e"},
		}
		env := runtime.NewEnv(ctx, step)
		result := env.Shell(ctx)
		assert.Equal(t, []string{"/bin/zsh", "-e"}, result)
	})

	t.Run("StepShellArgsOverrideInheritedDAGShellArgs", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Shell:     "/bin/bash",
			ShellArgs: []string{"-c"},
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		step := ir.Step{
			Name:      "test-step",
			ShellArgs: []string{"-e", "-c"},
		}
		env := runtime.NewEnv(ctx, step)
		result := env.Shell(ctx)
		assert.Equal(t, []string{"/bin/bash", "-e", "-c"}, result)
	})

	t.Run("StepShellArgsEmptyClearsInheritedDAGShellArgs", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Shell:     "/bin/bash",
			ShellArgs: []string{"-e", "-c"},
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		step := ir.Step{
			Name:      "test-step",
			ShellArgs: []string{},
		}
		env := runtime.NewEnv(ctx, step)
		result := env.Shell(ctx)
		assert.Equal(t, []string{"/bin/bash"}, result)
	})

	t.Run("StepShellArgsExtendDefaultShell", func(t *testing.T) {
		t.Parallel()
		ctx := config.WithConfig(context.Background(), &config.Config{
			Core: config.Core{
				DefaultShell: "/bin/custom",
			},
		})
		dag := &ir.DAG{}
		ctx = runtime.NewContext(ctx, dag, "test-run", "test.log")
		step := ir.Step{
			Name:      "test-step",
			ShellArgs: []string{"-e", "-c"},
		}
		env := runtime.NewEnv(ctx, step)
		result := env.Shell(ctx)
		assert.Equal(t, []string{"/bin/custom", "-e", "-c"}, result)
	})

	t.Run("FallsBackToDAGShell", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Shell:     "/bin/bash",
			ShellArgs: []string{"-c"},
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		step := ir.Step{
			Name: "test-step",
			// No step-level shell
		}
		env := runtime.NewEnv(ctx, step)
		result := env.Shell(ctx)
		assert.Equal(t, []string{"/bin/bash", "-c"}, result)
	})

	t.Run("ExpandsStepShellWithEnvVars", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Env: []string{"MY_STEP_SHELL=/bin/fish"},
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		step := ir.Step{
			Name:  "test-step",
			Shell: "$MY_STEP_SHELL",
		}
		env := runtime.NewEnv(ctx, step)
		result := env.Shell(ctx)
		assert.Equal(t, []string{"/bin/fish"}, result)
	})

	t.Run("ExpandsStepShellWithConstRefs", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Consts: map[string]any{"shell": "/bin/fish", "arg": "-c"},
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		step := ir.Step{
			Name:      "test-step",
			Shell:     "${consts.shell}",
			ShellArgs: []string{"${consts.arg}"},
		}
		env := runtime.NewEnv(ctx, step)
		result := env.Shell(ctx)
		assert.Equal(t, []string{"/bin/fish", "-c"}, result)
	})

	t.Run("ExpandsDAGShellWithEnvVars", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Env:   []string{"MY_DAG_SHELL=/bin/ksh"},
			Shell: "$MY_DAG_SHELL",
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		step := ir.Step{Name: "test-step"}
		env := runtime.NewEnv(ctx, step)
		result := env.Shell(ctx)
		assert.Equal(t, []string{"/bin/ksh"}, result)
	})

	t.Run("UsesDAGEnvVarsForExpansion", func(t *testing.T) {
		t.Parallel()
		dag := &ir.DAG{
			Env:   []string{"CUSTOM_SHELL=/bin/custom"},
			Shell: "$CUSTOM_SHELL",
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
		step := ir.Step{Name: "test-step"}
		env := runtime.NewEnv(ctx, step)
		result := env.Shell(ctx)
		assert.Equal(t, []string{"/bin/custom"}, result)
	})
}

func TestEnvResolveShellResolvesParams(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Shell:     "/bin/sh",
		ShellArgs: []string{"${params.shell_arg}"},
		ParamDefs: []ir.ParamDef{{
			Name: "shell_arg",
			Type: ir.ParamDefTypeString,
		}},
		Params: []string{"shell_arg=-c"},
	}
	ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
	env := runtime.NewEnv(ctx, ir.Step{Name: "test-step"})

	got, err := env.ResolveShell(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"/bin/sh", "-c"}, got)
}

func TestEnvResolveShellResolvesStepShellArgsWithInheritedDAGShell(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Shell:     "/bin/sh",
		ShellArgs: []string{"-c"},
		ParamDefs: []ir.ParamDef{{
			Name: "shell_arg",
			Type: ir.ParamDefTypeString,
		}},
		Params: []string{"shell_arg=-ec"},
	}
	ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
	env := runtime.NewEnv(ctx, ir.Step{
		Name:      "test-step",
		ShellArgs: []string{"${params.shell_arg}"},
	})

	got, err := env.ResolveShell(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"/bin/sh", "-ec"}, got)
}

// A sandboxed step that chooses no shell gets /bin/sh, not the default shell
// of the host that loaded the DAG, also after the DAG is stored and read
// again, as for a retry. A shell that the DAG chooses applies.
func TestSandboxShell(t *testing.T) {
	t.Setenv("SHELL", "/usr/local/bin/zsh")
	t.Setenv("DAGU_DEFAULT_SHELL", "")

	for _, tc := range []struct {
		name, base, yaml string
		want             []string
	}{
		{name: "NoShell", yaml: "steps:\n  - run: echo ok\n", want: []string{runtime.SandboxDefaultShell}},
		{name: "ShellArgs", yaml: "shell_args: [-e]\nsteps:\n  - run: echo ok\n", want: []string{runtime.SandboxDefaultShell, "-e"}},
		{name: "DAGShell", yaml: "shell: bash -e\nsteps:\n  - run: echo ok\n", want: []string{"bash", "-e"}},
		{name: "BaseShell", base: "shell: bash -e\n", yaml: "steps:\n  - run: echo ok\n", want: []string{"bash", "-e"}},
		{name: "DAGShellWithBase", base: "env: [{ A: b }]\n", yaml: "shell: bash -e\nsteps:\n  - run: echo ok\n", want: []string{"bash", "-e"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var opts []spec.LoadOption
			if tc.base != "" {
				opts = append(opts, spec.WithBaseConfigContent([]byte(tc.base)))
			}
			loaded, err := spec.LoadYAML(context.Background(), []byte(tc.yaml), opts...)
			require.NoError(t, err)
			data, err := json.Marshal(loaded)
			require.NoError(t, err)
			var stored ir.DAG
			require.NoError(t, json.Unmarshal(data, &stored))

			for _, dag := range []*ir.DAG{loaded, &stored} {
				ctx := runtime.NewContext(context.Background(), dag, "run-1", "run.log")
				got, err := runtime.NewEnv(ctx, dag.Steps[0]).SandboxShell(ctx)
				require.NoError(t, err)
				assert.Equal(t, tc.want, got)
			}
		})
	}
}

func TestEnvResolveShellClearsDAGShellArgsFromYAML(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
shell: /bin/bash
shell_args:
  - -e
  - -c
steps:
  - name: test-step
    run: echo ok
    with:
      shell_args: []
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
	env := runtime.NewEnv(ctx, dag.Steps[0])

	got, err := env.ResolveShell(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"/bin/bash"}, got)
}

func TestEnvResolveShellPreservesMissingParam(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Shell:     "/bin/sh",
		ShellArgs: []string{"${params.shell_arg}"},
		ParamDefs: []ir.ParamDef{{
			Name: "shell_arg",
			Type: ir.ParamDefTypeString,
		}},
	}
	ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")
	env := runtime.NewEnv(ctx, ir.Step{Name: "test-step"})

	got, err := env.ResolveShell(ctx)
	require.NoError(t, err)
	assert.Equal(t, []string{"/bin/sh", "${params.shell_arg}"}, got)
}

func TestConstResolutionInWorkingDirs(t *testing.T) {
	t.Parallel()

	t.Run("DAGWorkingDir", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		dagDir := filepath.Join(root, "dag-root")
		dag := &ir.DAG{
			Consts:             map[string]any{"root": dagDir},
			WorkingDir:         "${consts.root}",
			WorkingDirExplicit: true,
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")

		env := runtime.NewEnv(ctx, ir.Step{Name: "test-step"})
		assert.Equal(t, dagDir, env.WorkingDir)
	})

	t.Run("StepWorkingDir", func(t *testing.T) {
		t.Parallel()

		root := t.TempDir()
		dagDir := filepath.Join(root, "dag-root")
		stepDir := filepath.Join(root, "step-root")
		dag := &ir.DAG{
			Consts:             map[string]any{"step_dir": stepDir},
			WorkingDir:         dagDir,
			WorkingDirExplicit: true,
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")

		env := runtime.NewEnv(ctx, ir.Step{Name: "test-step", Dir: "${consts.step_dir}"})
		assert.Equal(t, stepDir, env.WorkingDir)
	})
}

func TestNewEnvWithErrorPreservesInvalidWorkingDirReferences(t *testing.T) {
	t.Parallel()

	t.Run("DAGWorkingDir", func(t *testing.T) {
		t.Parallel()

		dag := &ir.DAG{
			Consts:             map[string]any{},
			WorkingDir:         "${consts.missing}",
			WorkingDirExplicit: true,
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")

		env, err := runtime.NewEnvWithError(ctx, ir.Step{Name: "test-step"})
		require.NoError(t, err)
		assert.Equal(t, "${consts.missing}", env.WorkingDir)
	})

	t.Run("StepWorkingDir", func(t *testing.T) {
		t.Parallel()

		dag := &ir.DAG{
			Consts:             map[string]any{},
			WorkingDir:         t.TempDir(),
			WorkingDirExplicit: true,
		}
		ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log")

		env, err := runtime.NewEnvWithError(ctx, ir.Step{Name: "test-step", Dir: "${consts.missing}"})
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(dag.WorkingDir, "${consts.missing}"), env.WorkingDir)
	})
}

func TestEnv_AllEnvsMap(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		setupEnv func(env runtime.Env) runtime.Env
		expected map[string]string
	}{
		{
			name: "CombinesVariables",
			setupEnv: func(env runtime.Env) runtime.Env {
				env.Scope = env.Scope.WithEntries(map[string]string{
					"VAR1": "value1",
					"VAR2": "value2",
					"ENV1": "env1",
					"ENV2": "env2",
				}, cmnvalue.EnvSourceStepEnv)
				return env
			},
			expected: map[string]string{
				"VAR1":                      "value1",
				"VAR2":                      "value2",
				"ENV1":                      "env1",
				"ENV2":                      "env2",
				runenv.EnvKeyDAGRunStepName: "test-step",
			},
		},
		{
			name: "EmptyScope",
			setupEnv: func(env runtime.Env) runtime.Env {
				return env
			},
			expected: map[string]string{
				runenv.EnvKeyDAGRunStepName: "test-step",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Create a temporary directory to use as DAG working directory
			tempDir := t.TempDir()

			// Set up DAG context with WorkingDir and BaseEnv
			dag := &ir.DAG{
				Name:       "test-dag",
				WorkingDir: tempDir,
			}
			ctx := runctx.NewContext(context.Background(), dag, "", "")

			env := runtime.NewEnv(ctx, ir.Step{Name: "test-step"})
			env = tt.setupEnv(env)

			// Use WithEnv to set the env in context, then call AllEnvsMap
			ctx = runtime.WithEnv(ctx, env)
			result := runtime.AllEnvsMap(ctx)

			// Check that all expected keys exist with correct values
			for key, expectedValue := range tt.expected {
				require.Equal(t, expectedValue, result[key], "key %s should have value %s", key, expectedValue)
			}
		})
	}
}

func TestNewEnvForStep_WorkingDirectory(t *testing.T) {
	t.Parallel()

	// Create a temporary directory for testing
	tempDir := t.TempDir()

	// Create subdirectory for relative path tests
	subDir := filepath.Join(tempDir, "subdir")
	require.NoError(t, os.Mkdir(subDir, 0755))

	// Create testdir in home for tilde tests
	homeDir, err := os.UserHomeDir()
	require.NoError(t, err)
	homeTempDir := filepath.Join(homeDir, "dagu_test_workdir")
	require.NoError(t, os.MkdirAll(homeTempDir, 0755))
	t.Cleanup(func() { _ = os.RemoveAll(homeTempDir) })

	tests := []struct {
		name        string
		step        ir.Step
		dagWorkDir  string // DAG's WorkingDir for context
		expectedDir string
	}{
		{
			name: "StepWithAbsoluteDirectory",
			step: ir.Step{
				Name: "test-step",
				Dir:  tempDir,
			},
			dagWorkDir:  "/some/dag/workdir",
			expectedDir: tempDir,
		},
		{
			name: "StepWithRelativeDirectory_ResolvesAgainstDAGWorkDir",
			step: ir.Step{
				Name: "test-step",
				Dir:  "./subdir",
			},
			dagWorkDir:  tempDir,
			expectedDir: subDir,
		},
		{
			name: "StepWithRelativeDirectory_NoLeadingDot",
			step: ir.Step{
				Name: "test-step",
				Dir:  "subdir",
			},
			dagWorkDir:  tempDir,
			expectedDir: subDir,
		},
		{
			name: "StepWithHomeDirectoryNotation",
			step: ir.Step{
				Name: "test-step",
				Dir:  "~/dagu_test_workdir",
			},
			dagWorkDir:  tempDir,
			expectedDir: homeTempDir,
		},
		{
			name: "StepWithNonExistentAbsoluteDirectory",
			step: ir.Step{
				Name: "test-step",
				Dir: func() string {
					if goruntime.GOOS == "windows" {
						return "C:\\non\\existent\\directory"
					}
					return "/non/existent/directory"
				}(),
			},
			dagWorkDir: tempDir,
			expectedDir: func() string {
				if goruntime.GOOS == "windows" {
					return "C:\\non\\existent\\directory"
				}
				return "/non/existent/directory"
			}(),
		},
		{
			name: "StepWithEnvironmentVariableInPath_Absolute",
			step: ir.Step{
				Name: "test-step",
				Dir: func() string {
					if goruntime.GOOS == "windows" {
						return "$USERPROFILE\\dagu_test_workdir"
					}
					return "$HOME/dagu_test_workdir"
				}(),
			},
			dagWorkDir:  tempDir,
			expectedDir: homeTempDir,
		},
		{
			name: "StepWithNoDir_InheritsDAGWorkDir",
			step: ir.Step{
				Name: "test-step",
				Dir:  "",
			},
			dagWorkDir:  tempDir,
			expectedDir: tempDir,
		},
		{
			name: "StepWithParentRelativeDirectory",
			step: ir.Step{
				Name: "test-step",
				Dir:  "../",
			},
			dagWorkDir:  subDir,
			expectedDir: tempDir,
		},
		{
			name: "DAGWorkDirWithTildePrefix",
			step: ir.Step{
				Name: "test-step",
				Dir:  "", // Empty - should inherit DAG WorkingDir
			},
			dagWorkDir:  "~/dagu_test_workdir",
			expectedDir: homeTempDir,
		},
		{
			name: "DAGWorkDirWithEnvVarExpandingToHome",
			step: ir.Step{
				Name: "test-step",
				Dir:  "", // Empty - should inherit DAG WorkingDir
			},
			dagWorkDir: func() string {
				if goruntime.GOOS == "windows" {
					return "$USERPROFILE\\dagu_test_workdir"
				}
				return "$HOME/dagu_test_workdir"
			}(),
			expectedDir: homeTempDir,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			// Set up DAG context with WorkingDir
			dag := &ir.DAG{
				Name:       "test-dag",
				WorkingDir: tt.dagWorkDir,
			}
			dagCtx := runctx.Context{
				DAG: dag,
			}
			ctx := runtime.WithDAGContext(context.Background(), dagCtx)

			env := runtime.NewEnv(ctx, tt.step)

			// Check that DAG_RUN_STEP_NAME is set via Scope
			val, ok := env.Scope.Get(runenv.EnvKeyDAGRunStepName)
			assert.True(t, ok, "DAG_RUN_STEP_NAME should be set")
			assert.Equal(t, tt.step.Name, val)

			// Resolve symlinks for comparison (macOS /var vs /private/var)
			expectedResolved, _ := filepath.EvalSymlinks(tt.expectedDir)
			actualResolved, _ := filepath.EvalSymlinks(env.WorkingDir)
			assert.Equal(t, expectedResolved, actualResolved)

			// PWD should match WorkingDir via Scope
			pwd, _ := env.Scope.Get("PWD")
			assert.Equal(t, env.WorkingDir, pwd)
		})
	}
}

func TestNewEnvForStep_ImplicitWorkingDirUsesDAGRunWorkDir(t *testing.T) {
	t.Parallel()

	staleSerializedDir := t.TempDir()
	runWorkDir := t.TempDir()

	dag := &ir.DAG{
		Name:       "test-dag",
		WorkingDir: staleSerializedDir,
	}
	ctx := runctx.NewContext(context.Background(), dag, "run-id", "", runctx.WithWorkDir(runWorkDir))

	env := runtime.NewEnv(ctx, ir.Step{Name: "test-step"})
	assert.Equal(t, runWorkDir, env.WorkingDir)
	pwd, _ := env.Scope.Get("PWD")
	assert.Equal(t, runWorkDir, pwd)

	env = runtime.NewEnv(ctx, ir.Step{Name: "relative-step", Dir: "child"})
	assert.Equal(t, filepath.Join(runWorkDir, "child"), env.WorkingDir)
}

func TestNewEnvForStep_ExplicitWorkingDirIgnoresDAGRunWorkDir(t *testing.T) {
	t.Parallel()

	explicitDir := t.TempDir()
	runWorkDir := t.TempDir()

	dag := &ir.DAG{
		Name:               "test-dag",
		WorkingDir:         explicitDir,
		WorkingDirExplicit: true,
	}
	ctx := runctx.NewContext(context.Background(), dag, "run-id", "", runctx.WithWorkDir(runWorkDir))

	env := runtime.NewEnv(ctx, ir.Step{Name: "test-step"})
	assert.Equal(t, explicitDir, env.WorkingDir)

	env = runtime.NewEnv(ctx, ir.Step{Name: "relative-step", Dir: "child"})
	assert.Equal(t, filepath.Join(explicitDir, "child"), env.WorkingDir)
}

func TestNewEnvForStep_BasicFields(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()

	// Set up DAG context with WorkingDir
	dag := &ir.DAG{
		Name:       "test-dag",
		WorkingDir: tempDir,
	}
	dagCtx := runctx.Context{
		DAG: dag,
	}
	ctx := runtime.WithDAGContext(context.Background(), dagCtx)

	step := ir.Step{
		Name: "test-step",
		Commands: []ir.CommandEntry{{
			Command:     "echo",
			Args:        []string{"hello", "arg1", "arg2"},
			CmdWithArgs: "echo hello arg1 arg2",
		}},
	}

	env := runtime.NewEnv(ctx, step)

	// Check basic fields
	assert.Equal(t, step, env.Step)
	assert.NotNil(t, env.Scope)
	assert.NotNil(t, env.StepMap)

	// Check that DAG_RUN_STEP_NAME is set via Scope
	stepName, _ := env.Scope.Get(runenv.EnvKeyDAGRunStepName)
	assert.Equal(t, "test-step", stepName)

	// Check that PWD is set to DAG's WorkingDir
	pwd, _ := env.Scope.Get("PWD")
	assert.Equal(t, tempDir, pwd)

	// Check that WorkingDir is set to DAG's WorkingDir
	assert.Equal(t, tempDir, env.WorkingDir)
}

func TestNewEnvUsesDAGScopeWhenContextHasInheritedEnv(t *testing.T) {
	t.Parallel()

	childScope := cmnvalue.NewEnvScope(nil, false).WithEntry("VALUE", "child", cmnvalue.EnvSourceDAGEnv)
	parentScope := cmnvalue.NewEnvScope(nil, false).WithEntry("VALUE", "parent", cmnvalue.EnvSourceStepEnv)
	ctx := runtime.WithDAGContext(context.Background(), runctx.Context{
		DAG:      &ir.DAG{Name: "child"},
		EnvScope: childScope,
	})
	ctx = runtime.WithEnv(ctx, runtime.Env{
		Scope:   parentScope,
		Foreach: cmnvalue.Values{"item": "one"},
	})

	env := runtime.NewEnv(ctx, ir.Step{Name: "child-step"})

	got, ok := env.Scope.Get("VALUE")
	require.True(t, ok)
	assert.Equal(t, "child", got)
	assert.Equal(t, cmnvalue.Values{"item": "one"}, env.Foreach)
}

// The foreach item a step runs in belongs to the step's run. A child run that
// starts in process has the context of that step, but its steps are not in the
// item.
func TestForeachItemStaysInRun(t *testing.T) {
	t.Parallel()

	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "parent"}, "parent-run", "")
	body := runtime.NewEnv(ctx, ir.Step{Name: "body"})
	body.Foreach = cmnvalue.Values{"item": "one"}
	body.ForeachItem = `"each"[0]`
	body.ForeachItemKey = `"each"["0"]`
	body.ForeachLane = `"each"[1]`
	body.ForeachParentEntries = []cmnvalue.EnvEntry{{Key: "REGION", Value: "eu", Source: cmnvalue.EnvSourceStepEnv}}
	ctx = runtime.WithEnv(ctx, body)

	dir := t.TempDir()
	step := ir.Step{Name: "step", Dir: filepath.Join(dir, "${foreach.item}")}

	inBody := runtime.NewEnv(ctx, step)
	assert.Equal(t, body.Foreach, inBody.Foreach)
	assert.Equal(t, body.ForeachItem, inBody.ForeachItem)
	assert.Equal(t, body.ForeachItemKey, inBody.ForeachItemKey)
	assert.Equal(t, body.ForeachLane, inBody.ForeachLane)
	region, _ := inBody.Scope.Get("REGION")
	assert.Equal(t, "eu", region)
	assert.Equal(t, filepath.Join(dir, "one"), inBody.WorkingDir)

	inChild := runtime.NewEnv(runtime.NewContext(ctx, &ir.DAG{Name: "child"}, "child-run", ""), step)
	assert.Empty(t, inChild.Foreach)
	assert.Empty(t, inChild.ForeachItem)
	assert.Empty(t, inChild.ForeachItemKey)
	assert.Empty(t, inChild.ForeachLane)
	_, ok := inChild.Scope.Get("REGION")
	assert.False(t, ok)
	assert.NotEqual(t, inBody.WorkingDir, inChild.WorkingDir)
}

func TestNewEnvForStep_WorkingDirectory_DAGEnvExpansion(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	subDir := filepath.Join(tempDir, "subdir")
	require.NoError(t, os.Mkdir(subDir, 0755))

	// Set up DAG context with WorkingDir and env vars
	dag := &ir.DAG{
		Name:       "test-dag",
		WorkingDir: tempDir,
		Env:        []string{"MY_SUBDIR=subdir"},
	}
	dagCtx := runctx.Context{
		DAG: dag,
	}
	ctx := runtime.WithDAGContext(context.Background(), dagCtx)

	step := ir.Step{
		Name: "test-step",
		Dir:  "./$MY_SUBDIR", // Uses DAG env var in relative path
	}

	env := runtime.NewEnv(ctx, step)

	// Resolve symlinks for comparison
	expectedResolved, _ := filepath.EvalSymlinks(subDir)
	actualResolved, _ := filepath.EvalSymlinks(env.WorkingDir)
	assert.Equal(t, expectedResolved, actualResolved)
}

func TestEnv_UserEnvsMap(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		setup    func(ctx context.Context) (context.Context, runtime.Env)
		expected map[string]string
	}{
		{
			name: "IncludesOutputsFromPreviousSteps",
			setup: func(ctx context.Context) (context.Context, runtime.Env) {
				dag := &ir.DAG{Env: []string{"DAG_VAR=dag_value"}}
				ctx = runtime.NewContext(ctx, dag, "test-run", "test.log")
				env := runtime.NewEnv(ctx, ir.Step{Name: "test"})
				env.Scope = env.Scope.WithEntry("OUTPUT_VAR", "output_value", cmnvalue.EnvSourceOutput)
				return ctx, env
			},
			expected: map[string]string{
				"DAG_VAR":    "dag_value",
				"OUTPUT_VAR": "output_value",
			},
		},
		{
			name: "StepEnvOverridesAll",
			setup: func(ctx context.Context) (context.Context, runtime.Env) {
				dag := &ir.DAG{Env: []string{"KEY=dag"}}
				secrets := []string{"KEY=secret"}
				ctx = runtime.NewContext(ctx, dag, "test-run", "test.log",
					runtime.WithSecrets(secrets),
				)

				step := ir.Step{Name: "test"}
				env := runtime.NewEnv(ctx, step)
				// Step env has highest precedence
				env.Scope = env.Scope.WithEntry("KEY", "step", cmnvalue.EnvSourceStepEnv)

				envCtx := runtime.WithEnv(ctx, env)
				return envCtx, env
			},
			expected: map[string]string{
				"KEY": "step",
			},
		},
		{
			name: "ExcludesOSEnvironment",
			setup: func(ctx context.Context) (context.Context, runtime.Env) {
				dag := &ir.DAG{Env: []string{"USER_VAR=user"}}
				ctx = runtime.NewContext(ctx, dag, "test-run", "test.log")
				env := runtime.NewEnv(ctx, ir.Step{Name: "test"})
				return ctx, env
			},
			expected: map[string]string{
				"USER_VAR": "user",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			_, env := tt.setup(ctx)

			result := env.UserEnvsMap()

			for key, expectedValue := range tt.expected {
				assert.Equal(t, expectedValue, result[key], "key %s should have value %s", key, expectedValue)
			}
			// Ensure OS env is not included (PATH should not be in result)
			_, hasPath := result["PATH"]
			assert.False(t, hasPath, "UserEnvsMap should not include OS environment variables like PATH")
		})
	}
}

func TestEnv_EvalString_Precedence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		setup    func(ctx context.Context) (context.Context, runtime.Env)
		input    string
		expected string
	}{
		{
			name: "StepEnvOverridesOutputVariablesAndDAGEnv",
			setup: func(ctx context.Context) (context.Context, runtime.Env) {
				// Create DAG with env variable
				dag := &ir.DAG{
					Env: []string{"FOO=from_dag"},
				}
				ctx = runtime.NewContext(ctx, dag, "test-run", "test.log")

				// Create executor env
				env := runtime.NewEnv(ctx, ir.Step{Name: "test"})

				// Set output variable
				env.Scope = env.Scope.WithEntry("FOO", "from_output", cmnvalue.EnvSourceOutput)

				// Set step env (highest precedence)
				env.Scope = env.Scope.WithEntry("FOO", "from_step", cmnvalue.EnvSourceStepEnv)

				return ctx, env
			},
			input:    "${FOO}",
			expected: "from_step",
		},
		{
			name: "OutputVariablesOverrideDAGEnv",
			setup: func(ctx context.Context) (context.Context, runtime.Env) {
				// Create DAG with env variable
				dag := &ir.DAG{
					Env: []string{"BAR=from_dag"},
				}
				ctx = runtime.NewContext(ctx, dag, "test-run", "test.log")

				// Create executor env
				env := runtime.NewEnv(ctx, ir.Step{Name: "test"})

				// Set output variable (higher precedence than DAG)
				env.Scope = env.Scope.WithEntry("BAR", "from_output", cmnvalue.EnvSourceOutput)

				return ctx, env
			},
			input:    "${BAR}",
			expected: "from_output",
		},
		{
			name: "DAGEnvUsedWhenNoOverrideExists",
			setup: func(ctx context.Context) (context.Context, runtime.Env) {
				// Create DAG with env variable
				dag := &ir.DAG{
					Env: []string{"BAZ=from_dag"},
				}
				ctx = runtime.NewContext(ctx, dag, "test-run", "test.log")

				// Create executor env
				env := runtime.NewEnv(ctx, ir.Step{Name: "test"})

				return ctx, env
			},
			input:    "${BAZ}",
			expected: "from_dag",
		},
		{
			name: "MultipleVariablesWithDifferentPrecedence",
			setup: func(ctx context.Context) (context.Context, runtime.Env) {
				// Create DAG with multiple env variables
				dag := &ir.DAG{
					Env: []string{"VAR1=dag1", "VAR2=dag2", "VAR3=dag3"},
				}
				ctx = runtime.NewContext(ctx, dag, "test-run", "test.log")

				// Create executor env
				env := runtime.NewEnv(ctx, ir.Step{Name: "test"})

				// Set output variables (VAR1, VAR2)
				env.Scope = env.Scope.WithEntries(map[string]string{
					"VAR1": "output1",
					"VAR2": "output2",
				}, cmnvalue.EnvSourceOutput)

				// Set step env (only for VAR1, highest precedence)
				env.Scope = env.Scope.WithEntry("VAR1", "step1", cmnvalue.EnvSourceStepEnv)

				return ctx, env
			},
			input:    "VAR1=${VAR1}, VAR2=${VAR2}, VAR3=${VAR3}",
			expected: "VAR1=step1, VAR2=output2, VAR3=dag3",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx := context.Background()
			ctx, env := tt.setup(ctx)
			ctx = runtime.WithEnv(ctx, env)

			result, err := runtime.ResolveString(ctx, tt.input, cmnvalue.WorkflowField("env"))
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestEnv_SpecialEnvVars_DAGParamsJSON(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{
		Name:       "test-dag",
		WorkingDir: t.TempDir(),
		ParamsJSON: `{"a":"b"}`,
	}
	ctx := runtime.NewContext(context.Background(), dag, "run-1", "test.log")

	env := runtime.NewEnv(ctx, ir.Step{Name: "step1"})
	ctx = runtime.WithEnv(ctx, env)
	result := runtime.AllEnvsMap(ctx)

	assert.Equal(t, `{"a":"b"}`, result[runenv.EnvKeyDAGParamsJSON])
	assert.Equal(t, `{"a":"b"}`, result[runenv.EnvKeyDAGParamsJSONCompat])
}

func TestEnv_SpecialEnvVars_DAGWikiDir(t *testing.T) {
	t.Parallel()

	wikiDir := filepath.Join(t.TempDir(), "wiki")
	cfg := &config.Config{}
	cfg.Paths.WikiDir = wikiDir
	ctx := config.WithConfig(context.Background(), cfg)
	dag := &ir.DAG{Name: "test-dag", WorkingDir: t.TempDir()}
	ctx = runtime.NewContext(ctx, dag, "run-1", "test.log")

	env := runtime.NewEnv(ctx, ir.Step{Name: "step1"})
	ctx = runtime.WithEnv(ctx, env)
	result := runtime.AllEnvsMap(ctx)

	expected := filepath.Join(wikiDir, dag.Name)
	assert.Equal(t, expected, result[runenv.EnvKeyDAGWikiDir])
	assert.Equal(t, expected, result[runenv.EnvKeyDAGDocsDir])
}

func TestEnv_SpecialEnvVars_DAGRunWorkDir(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	dag := &ir.DAG{Name: "test-dag", WorkingDir: t.TempDir()}
	workDir := filepath.Join(t.TempDir(), "work")
	ctx = runtime.NewContext(ctx, dag, "run-1", "test.log",
		runtime.WithWorkDir(workDir),
	)

	env := runtime.NewEnv(ctx, ir.Step{Name: "step1"})
	ctx = runtime.WithEnv(ctx, env)
	result := runtime.AllEnvsMap(ctx)
	assert.Equal(t, workDir, result[runenv.EnvKeyDAGRunWorkDir])
}

func TestEnv_DirectCommandOSExpansionDoesNotInjectHostEnv(t *testing.T) {
	t.Setenv("DAGU_RUNTIME_HOST_ONLY", "from-os")

	ctx := runtime.NewContext(context.Background(), &ir.DAG{Name: "test-dag"}, "run-1", "test.log")
	env := runtime.NewEnv(ctx, ir.Step{Name: "step1"})
	ctx = runtime.WithEnv(ctx, env)

	got, err := runtime.ResolveString(ctx, "$DAGU_RUNTIME_HOST_ONLY", cmnvalue.DirectCommandField("command", cmnvalue.CommandContext{}))
	require.NoError(t, err)
	assert.Equal(t, "from-os", got)

	allEnvs := runtime.AllEnvsMap(ctx)
	assert.NotContains(t, allEnvs, "DAGU_RUNTIME_HOST_ONLY")
}

// Spec 103, "Step scope": the SMTP login and the mail accounts are read by
// Dagu alone, so a mail step resolves them with every secret of the run, also
// in a DAG with step scope where the step lists none.
func TestMailConfigReadsEverySecret(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{
		SecretStepScope: true,
		SMTP:            &ir.SMTPConfig{Host: "smtp.example.com", Port: "587", Username: "bot", Password: "${SMTP_PASSWORD}"},
		MailAccounts: map[string]*ir.MailAccount{
			"bot@example.com": {Username: "bot", Password: "${SMTP_PASSWORD}"},
		},
		Steps: []ir.Step{{Name: "notify"}},
	}
	ctx := runtime.NewContext(context.Background(), dag, "test-run", "test.log",
		runtime.WithSecrets([]string{"SMTP_PASSWORD=smtp-value"}))
	ctx = runtime.WithDAGContext(ctx, runtime.GetDAGContext(ctx).StepContext(dag.Steps[0]))
	env := runtime.NewEnv(ctx, dag.Steps[0])
	_, got := env.Scope.Get("SMTP_PASSWORD")
	require.False(t, got, "the step does not get the secret")

	mailer, err := env.MailerConfig(ctx)
	require.NoError(t, err)
	assert.Equal(t, "smtp-value", mailer.Password)
	account, err := env.MailAccount(ctx, "bot@example.com")
	require.NoError(t, err)
	assert.Equal(t, "smtp-value", account.Password)
}

func TestInferredSkillToolsAreScopedToHostHarnessStep(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{
		WorkingDir: t.TempDir(),
		Env:        []string{"PATH=/image/bin", "USER_VAR=user"},
		Tools: &ir.ToolConfig{Packages: []ir.ToolPackage{{
			Package: "nodejs/node", InferredForHarnessSkills: true,
		}}},
	}
	ctx := runtime.NewContext(t.Context(), dag, "run", "run.log",
		runtime.WithToolEnvs("PATH=/worker/bin", "DAGU_TOOLS_MANIFEST=/worker/manifest.json"))
	skills := ir.Step{
		Name: "local",
		ExecutorConfig: ir.ExecutorConfig{
			Type: "harness",
			Config: map[string]any{"skills": []map[string]any{
				{"source": "owner/repo", "name": "implement"},
			}},
		},
	}
	local := runtime.NewEnv(ctx, skills)
	require.Equal(t, "/worker/bin"+string(os.PathListSeparator)+"/image/bin", local.UserEnvsMap()["PATH"])
	require.Equal(t, "/worker/manifest.json", local.UserEnvsMap()["DAGU_TOOLS_MANIFEST"])

	for _, step := range []ir.Step{
		{Name: "other-harness", ExecutorConfig: ir.ExecutorConfig{Type: "harness"}, Container: &ir.Container{}},
		{Name: "docker", ExecutorConfig: ir.ExecutorConfig{Type: "docker"}},
		{Name: "ssh", ExecutorConfig: ir.ExecutorConfig{Type: "ssh"}},
		{Name: "command", ExecutorConfig: ir.ExecutorConfig{Type: "command"}},
	} {
		env := runtime.NewEnv(ctx, step)
		require.Equal(t, "/image/bin", env.UserEnvsMap()["PATH"], step.Name)
		require.NotContains(t, env.UserEnvsMap(), "DAGU_TOOLS_MANIFEST", step.Name)
		require.Equal(t, "user", env.UserEnvsMap()["USER_VAR"], step.Name)
	}
}

func TestInferredSkillToolsPreserveSecretPath(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{
		WorkingDir: t.TempDir(),
		Env:        []string{"PATH=/dag/bin"},
		Tools: &ir.ToolConfig{Packages: []ir.ToolPackage{{
			Package: "nodejs/node", InferredForHarnessSkills: true,
		}}},
	}
	ctx := runtime.NewContext(t.Context(), dag, "run", "run.log",
		runtime.WithToolEnvs("PATH=/worker/bin"+string(os.PathListSeparator)+"/base/bin", "DAGU_TOOLS_MANIFEST=/worker/manifest.json"),
		runtime.WithSecrets([]string{"PATH=/secret/bin", "inferred_skill_original_path=existing-secret", "inferred_skill_original_path_=another-secret"}))
	step := ir.Step{ExecutorConfig: ir.ExecutorConfig{
		Type: "harness",
		Config: map[string]any{"skills": []map[string]any{
			{"source": "owner/repo", "name": "implement"},
		}},
	}}
	env := runtime.NewEnv(ctx, step)
	combined := "/worker/bin" + string(os.PathListSeparator) + "/secret/bin"
	require.Equal(t, combined, env.UserEnvsMap()["PATH"])
	require.Equal(t, combined, env.Scope.AllSecrets()["PATH"])
	require.Equal(t, "existing-secret", env.Scope.AllSecrets()["inferred_skill_original_path"])
	require.Equal(t, "another-secret", env.Scope.AllSecrets()["inferred_skill_original_path_"])
	require.Equal(t, "/secret/bin", env.Scope.AllSecrets()["inferred_skill_original_path__"])
	other := runtime.NewEnv(ctx, ir.Step{})
	require.Equal(t, "/secret/bin", other.UserEnvsMap()["PATH"])
}

func TestInferredSkillToolsUseEffectiveWindowsPath(t *testing.T) {
	t.Parallel()
	if goruntime.GOOS != "windows" {
		t.Skip("Windows environment keys are case-insensitive")
	}
	base := cmnvalue.NewEnvScope(nil, false).WithEntry("PATH", "C:\\base", cmnvalue.EnvSourceOS)
	scope := base.WithEntry("Path", "C:\\project\\bin", cmnvalue.EnvSourceSecret)
	ctx := runtime.WithDAGContext(t.Context(), runctx.Context{
		DAG:      &ir.DAG{WorkingDir: t.TempDir()},
		EnvScope: scope,
		HarnessSkillToolEnvs: map[string]string{
			"PATH": "C:\\worker\\bin;C:\\base",
		},
	})
	step := ir.Step{ExecutorConfig: ir.ExecutorConfig{
		Type: "harness",
		Config: map[string]any{"skills": []map[string]any{
			{"source": "owner/repo", "name": "implement"},
		}},
	}}
	env := runtime.NewEnv(ctx, step)
	require.Equal(t, "C:\\worker\\bin;C:\\project\\bin", env.UserEnvsMap()["PATH"])
	require.Equal(t, "C:\\worker\\bin;C:\\project\\bin", env.Scope.AllSecrets()["PATH"])
	require.Equal(t, "C:\\project\\bin", env.Scope.AllSecrets()["inferred_skill_original_path"])
}

func TestMixedSkillToolsAreScopedToHostHarnessStep(t *testing.T) {
	t.Parallel()
	dag := &ir.DAG{
		WorkingDir: t.TempDir(),
		Tools: &ir.ToolConfig{Packages: []ir.ToolPackage{
			{Package: "jqlang/jq"},
			{Package: "nodejs/node", InferredForHarnessSkills: true},
		}},
	}
	explicitPath := "/explicit/bin" + string(os.PathListSeparator) + "/ambient"
	ctx := runtime.NewContext(t.Context(), dag, "run", "run.log",
		runtime.WithToolEnvs("PATH="+explicitPath, tools.EnvManifest+"=/explicit/manifest.json",
			tools.HarnessSkillEnvPrefix+"PATH=/combined/bin"+string(os.PathListSeparator)+"/ambient",
			tools.HarnessSkillEnvPrefix+tools.EnvManifest+"=/combined/manifest.json"))
	step := ir.Step{ExecutorConfig: ir.ExecutorConfig{
		Type: "harness",
		Config: map[string]any{"skills": []map[string]any{
			{"source": "owner/repo", "name": "implement"},
		}},
	}}
	local := runtime.NewEnv(ctx, step)
	require.Equal(t, "/combined/bin"+string(os.PathListSeparator)+explicitPath, local.UserEnvsMap()["PATH"])
	require.Equal(t, "/combined/manifest.json", local.UserEnvsMap()[tools.EnvManifest])
	other := runtime.NewEnv(ctx, ir.Step{})
	require.Equal(t, explicitPath, other.UserEnvsMap()["PATH"])
	require.Equal(t, "/explicit/manifest.json", other.UserEnvsMap()[tools.EnvManifest])
	for _, env := range []runtime.Env{local, other} {
		require.NotContains(t, env.UserEnvsMap(), tools.HarnessSkillEnvPrefix+"PATH")
		require.NotContains(t, env.UserEnvsMap(), tools.HarnessSkillEnvPrefix+tools.EnvManifest)
	}
}
