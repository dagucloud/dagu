// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	cmnschema "github.com/dagucloud/dagu/v2/internal/cmn/schema"

	"github.com/dagucloud/dagu/v2/internal/executor/registry"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec/types"
	"github.com/goccy/go-yaml"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMain(m *testing.M) {
	// Register executor capabilities for testing.
	// In production, this is done by runtime/builtin init functions.

	// Command executors: support command, multiple commands, script, shell, stdin
	for _, t := range []string{"", "shell", "command"} {
		registry.RegisterExecutorCapabilities(t, registry.ExecutorCapabilities{
			Command: true, MultipleCommands: true, Script: true, Shell: true, Stdin: true, Identity: true,
		})
	}
	// Docker: supports command, multiple commands, and container
	for _, t := range []string{"docker", "container"} {
		registry.RegisterExecutorCapabilities(t, registry.ExecutorCapabilities{
			Command: true, MultipleCommands: true, Container: true, Identity: true,
		})
	}
	// SSH: supports command, multiple commands, and shell
	registry.RegisterExecutorCapabilities("ssh", registry.ExecutorCapabilities{
		Command: true, MultipleCommands: true, Shell: true,
	})
	// jq and http: support command and script
	registry.RegisterExecutorCapabilities("jq", registry.ExecutorCapabilities{Command: true, Script: true})
	registry.RegisterExecutorCapabilities("js", registry.ExecutorCapabilities{Script: true})
	registry.RegisterExecutorCapabilities("http", registry.ExecutorCapabilities{Command: true, Script: true})
	// SQL and ClickHouse executors: support query command and script execution
	for _, t := range []string{"postgres", "sqlite", "clickhouse"} {
		registry.RegisterExecutorCapabilities(t, registry.ExecutorCapabilities{Command: true, Script: true})
	}
	// kubernetes: supports a single command only
	for _, t := range []string{"kubernetes", "k8s"} {
		registry.RegisterExecutorCapabilities(t, registry.ExecutorCapabilities{Command: true})
	}
	// archive: supports command only
	registry.RegisterExecutorCapabilities("archive", registry.ExecutorCapabilities{Command: true})
	// artifact: supports command only
	registry.RegisterExecutorCapabilities("artifact", registry.ExecutorCapabilities{Command: true})
	// file: supports command only and takes path inputs
	registry.RegisterExecutorCapabilities("file", registry.ExecutorCapabilities{
		Command: true, PathInputs: []string{"path", "source", "destination"},
	})
	// data: supports operation commands only
	registry.RegisterExecutorCapabilities("data", registry.ExecutorCapabilities{Command: true})
	// wait: supports command only
	registry.RegisterExecutorCapabilities("wait", registry.ExecutorCapabilities{Command: true})
	// git: supports command only
	registry.RegisterExecutorCapabilities("git", registry.ExecutorCapabilities{Command: true})
	// dag/subworkflow/parallel/dag_enqueue: support SubDAG and WorkerSelector
	for _, t := range []string{"dag", "subworkflow", "parallel", ir.ExecutorTypeDAGEnqueue} {
		registry.RegisterExecutorCapabilities(t, registry.ExecutorCapabilities{
			SubDAG: true, WorkerSelector: true,
		})
	}
	// mail: search and organize operations
	registry.RegisterExecutorCapabilities("mail", registry.ExecutorCapabilities{Command: true})
	// log: no command support
	registry.RegisterExecutorCapabilities("log", registry.ExecutorCapabilities{})
	// template: supports script and takes a path input
	registry.RegisterExecutorCapabilities("template", registry.ExecutorCapabilities{
		Script: true, PathInputs: []string{"output"},
	})
	// outputs: supports write command
	registry.RegisterExecutorCapabilities("outputs", registry.ExecutorCapabilities{Command: true})
	// state: supports operation commands only
	registry.RegisterExecutorCapabilities("state", registry.ExecutorCapabilities{Command: true})
	// chat: LLM executor
	registry.RegisterExecutorCapabilities("chat", registry.ExecutorCapabilities{LLM: true, Messages: true})
	// llm_tool: uses an llm config without chat messages
	registry.RegisterExecutorCapabilities("llm_tool", registry.ExecutorCapabilities{LLM: true})
	// computer: uses an llm config without chat messages
	registry.RegisterExecutorCapabilities(ir.ExecutorTypeComputer, registry.ExecutorCapabilities{LLM: true})

	os.Exit(m.Run())
}

// testStepBuildContext creates a stepBuildContext for testing
func testStepBuildContext() stepBuildContext {
	return stepBuildContext{
		buildContext: buildContext{
			ctx:   context.Background(),
			file:  "/test/dag.yaml",
			opts:  buildOpts{},
			index: 0,
		},
	}
}

// Helper to create ShellValue from string
func shellValue(s string) types.ShellValue {
	var v types.ShellValue
	_ = yaml.Unmarshal([]byte(`"`+s+`"`), &v)
	return v
}

// Helper to create ShellValue from array
func shellValueArray(args []string) types.ShellValue {
	var v types.ShellValue
	data, _ := yaml.Marshal(args)
	_ = yaml.Unmarshal(data, &v)
	return v
}

// Helper to create ContinueOnValue from string
func continueOnValue(s string) types.ContinueOnValue {
	var v types.ContinueOnValue
	_ = yaml.Unmarshal([]byte(`"`+s+`"`), &v)
	return v
}

// Helper to create ContinueOnValue from map
func continueOnValueMap(m map[string]any) types.ContinueOnValue {
	var v types.ContinueOnValue
	data, _ := yaml.Marshal(m)
	_ = yaml.Unmarshal(data, &v)
	return v
}

// Helper to create EnvValue from map
func envValueMap(m map[string]string) types.EnvValue {
	var v types.EnvValue
	data, _ := yaml.Marshal(m)
	_ = yaml.Unmarshal(data, &v)
	return v
}

func TestBuildStepName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{name: "SimpleName", input: "my-step", expected: "my-step"},
		{name: "Trimmed", input: "  step  ", expected: "step"},
		{name: "Empty", input: "", expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Name: tt.input}
			result, err := buildStepName(testStepBuildContext(), s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepID(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{name: "SimpleID", input: "step-1", expected: "step-1"},
		{name: "Trimmed", input: "  id  ", expected: "id"},
		{name: "Empty", input: "", expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{ID: tt.input}
			result, err := buildStepID(testStepBuildContext(), s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepDescription(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{name: "SimpleDescription", input: "My step description", expected: "My step description"},
		{name: "Trimmed", input: "  description  ", expected: "description"},
		{name: "Empty", input: "", expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Description: tt.input}
			result, err := buildStepDescription(testStepBuildContext(), s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepShellPackages(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    []string
		expected []string
	}{
		{name: "SinglePackage", input: []string{"python3"}, expected: []string{"python3"}},
		{name: "MultiplePackages", input: []string{"python3", "nodejs"}, expected: []string{"python3", "nodejs"}},
		{name: "Empty", input: nil, expected: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{ShellPackages: tt.input}
			result, err := buildStepShellPackages(testStepBuildContext(), s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepScript(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{name: "SimpleScript", input: "echo hello", expected: "echo hello"},
		{name: "MultilineScript", input: "echo hello\necho world", expected: "echo hello\necho world"},
		{name: "Trimmed", input: "  script  \n", expected: "script"},
		{name: "Empty", input: "", expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Script: tt.input}
			result, err := buildStepScript(testStepBuildContext(), s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestLoadYAMLLogStep(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - name: announce
    action: log.write
    with:
      message: "Deploying ${ENVIRONMENT}"
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)
	assert.Equal(t, "announce", dag.Steps[0].Name)
	assert.Equal(t, "log", dag.Steps[0].ExecutorConfig.Type)
	assert.Equal(t, "Deploying ${ENVIRONMENT}", dag.Steps[0].ExecutorConfig.Config["message"])
}

func TestBuildStepStdout(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    any
		expected string
	}{
		{name: "SimplePath", input: "/tmp/output.log", expected: "/tmp/output.log"},
		{name: "Trimmed", input: "  /tmp/out.log  ", expected: "/tmp/out.log"},
		{name: "Artifact", input: map[string]any{"artifact": "reports/report.md"}, expected: ""},
		{name: "TrimmedArtifact", input: map[string]any{"artifact": "  reports/report.md  "}, expected: ""},
		{name: "Empty", input: "", expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Stdout: tt.input}
			redirect, err := buildStepOutputRedirect("stdout", s.Stdout, true)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, redirect.filePath)
		})
	}
}

func TestBuildStepStdoutRejectsInvalidArtifactPath(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		path string
	}{
		{name: "Empty", path: ""},
		{name: "Absolute", path: "/tmp/report.md"},
		{name: "ParentTraversal", path: "../report.md"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Stdout: map[string]any{"artifact": tt.path}}
			_, err := buildStepOutputRedirect("stdout", s.Stdout, true)
			require.Error(t, err)
		})
	}
}

func TestBuildStepStdoutArtifact(t *testing.T) {
	t.Parallel()

	s := &step{Stdout: map[string]any{"artifact": " reports/report.md "}}
	redirect, err := buildStepOutputRedirect("stdout", s.Stdout, true)
	require.NoError(t, err)
	assert.Equal(t, "reports/report.md", redirect.artifactPath)
}

func TestBuildStepStderr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    any
		expected string
	}{
		{name: "SimplePath", input: "/tmp/error.log", expected: "/tmp/error.log"},
		{name: "Trimmed", input: "  /tmp/err.log  ", expected: "/tmp/err.log"},
		{name: "Artifact", input: map[string]any{"artifact": "reports/errors.txt"}, expected: ""},
		{name: "Empty", input: "", expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Stderr: tt.input}
			redirect, err := buildStepOutputRedirect("stderr", s.Stderr, false)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, redirect.filePath)
		})
	}
}

func TestBuildStepStderrArtifact(t *testing.T) {
	t.Parallel()

	s := &step{Stderr: map[string]any{"artifact": " reports/report.err "}}
	redirect, err := buildStepOutputRedirect("stderr", s.Stderr, false)
	require.NoError(t, err)
	assert.Equal(t, "reports/report.err", redirect.artifactPath)
}

func TestBuildStepMailOnError(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    bool
		expected bool
	}{
		{name: "True", input: true, expected: true},
		{name: "False", input: false, expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{MailOnError: tt.input}
			result, err := buildStepMailOnError(testStepBuildContext(), s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepWorkerSelector(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    map[string]string
		expected map[string]string
	}{
		{name: "SingleLabel", input: map[string]string{"env": "prod"}, expected: map[string]string{"env": "prod"}},
		{name: "MultipleLabels", input: map[string]string{"env": "prod", "region": "us-west"}, expected: map[string]string{"env": "prod", "region": "us-west"}},
		{name: "Empty", input: nil, expected: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{WorkerSelector: tt.input}
			result, err := buildStepWorkerSelector(testStepBuildContext(), s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepWorkingDir(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		workingDir string
		expected   string
	}{
		{name: "FromWorkingDir", workingDir: "/path/to/dir", expected: "/path/to/dir"},
		{name: "Trimmed", workingDir: "  /path  ", expected: "/path"},
		{name: "Empty", workingDir: "", expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{WorkingDir: tt.workingDir}
			result, err := buildStepWorkingDir(testStepBuildContext(), s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepShell(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		shell    types.ShellValue
		expected string
	}{
		{name: "SimpleShell", shell: shellValue("bash"), expected: "bash"},
		{name: "ShellWithArgsAsString", shell: shellValue("bash -e"), expected: "bash"},
		{name: "ShellAsArray", shell: shellValueArray([]string{"bash", "-e", "-x"}), expected: "bash"},
		{name: "Empty", shell: types.ShellValue{}, expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Shell: tt.shell}
			var out ir.Step
			require.NoError(t, stepShellField().apply(testStepBuildContext(), s, &out))
			assert.Equal(t, tt.expected, out.Shell)
		})
	}
}

func TestBuildStepShellArgs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		shell    types.ShellValue
		expected []string
	}{
		{name: "NoArgs", shell: shellValue("bash"), expected: []string{}},
		{name: "ShellWithArgsAsString", shell: shellValue("bash -e"), expected: []string{"-e"}},
		{name: "ShellAsArray", shell: shellValueArray([]string{"bash", "-e", "-x"}), expected: []string{"-e", "-x"}},
		{name: "Empty", shell: types.ShellValue{}, expected: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Shell: tt.shell}
			var out ir.Step
			require.NoError(t, stepShellField().apply(testStepBuildContext(), s, &out))
			assert.Equal(t, tt.expected, out.ShellArgs)
		})
	}
}

func TestBuildStepTimeout(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    int
		expected time.Duration
		wantErr  bool
	}{
		{name: "PositiveTimeout", input: 60, expected: 60 * time.Second},
		{name: "ZeroTimeout", input: 0, expected: 0},
		{name: "NegativeTimeout", input: -1, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{TimeoutSec: tt.input}
			result, err := buildStepTimeout(testStepBuildContext(), s)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepDepends(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		depends  types.StringOrArray
		expected []string
	}{
		{name: "SingleDependency", depends: stringOrArray("step1"), expected: []string{"step1"}},
		{name: "MultipleDependencies", depends: stringOrArrayList([]string{"step1", "step2"}), expected: []string{"step1", "step2"}},
		{name: "Empty", depends: types.StringOrArray{}, expected: nil},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Depends: tt.depends}
			result, err := buildStepDepends(testStepBuildContext(), s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepFileDependencies(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		dependencies types.StringOrArray
		expected     []string
		wantErr      bool
	}{
		{name: "Single", dependencies: stringOrArray("scripts/run.sh"), expected: []string{"scripts/run.sh"}},
		{name: "Multiple", dependencies: stringOrArrayList([]string{"scripts/**", "config/app.yaml"}), expected: []string{"scripts/**", "config/app.yaml"}},
		{name: "Omitted", dependencies: types.StringOrArray{}, expected: nil},
		{name: "EmptyArray", dependencies: stringOrArrayList(nil), wantErr: true},
		{name: "EmptyItem", dependencies: stringOrArray(" "), wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result, err := buildStepFileDependencies(testStepBuildContext(), &step{Dependencies: tt.dependencies})
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepExplicitlyNoDeps(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		depends  types.StringOrArray
		expected bool
	}{
		{name: "ExplicitEmptyArray", depends: stringOrArrayList([]string{}), expected: true},
		{name: "HasDependencies", depends: stringOrArrayList([]string{"step1"}), expected: false},
		{name: "ZeroValue", depends: types.StringOrArray{}, expected: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Depends: tt.depends}
			result, err := buildStepExplicitlyNoDeps(testStepBuildContext(), s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepContinueOn(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		continueOn types.ContinueOnValue
		expected   ir.ContinueOn
	}{
		{
			name:       "SkippedString",
			continueOn: continueOnValue("skipped"),
			expected:   ir.ContinueOn{Skipped: true},
		},
		{
			name:       "FailedString",
			continueOn: continueOnValue("failed"),
			expected:   ir.ContinueOn{Failure: true},
		},
		{
			name: "ObjectWithMultipleFields",
			continueOn: continueOnValueMap(map[string]any{
				"skipped":      true,
				"failed":       true,
				"mark_success": true,
			}),
			expected: ir.ContinueOn{Skipped: true, Failure: true, MarkSuccess: true},
		},
		{
			name:       "Empty",
			continueOn: types.ContinueOnValue{},
			expected:   ir.ContinueOn{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{ContinueOn: tt.continueOn}
			result, err := buildStepContinueOn(testStepBuildContext(), s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

// An unusable pattern here used to reach runtime, where a numeric comparison
// was matched as the literal text it is written as and an uncompilable regexp
// was dropped, both without reporting anything.
func TestBuildStepContinueOnOutputPattern(t *testing.T) {
	t.Parallel()

	build := func(pattern string) error {
		s := &step{ContinueOn: continueOnValueMap(map[string]any{"output": []string{pattern}})}
		_, err := buildStepContinueOn(testStepBuildContext(), s)
		return err
	}

	t.Run("Valid", func(t *testing.T) {
		t.Parallel()

		// re: matches the text of a numeric comparison literally.
		for _, pattern := range []string{"WARNING", "re:^ERROR.*", "re:num:>=5"} {
			require.NoError(t, build(pattern), "pattern %q should be accepted", pattern)
		}
	})

	t.Run("Numeric", func(t *testing.T) {
		t.Parallel()

		for _, pattern := range []string{"num:>=5", "num:", "num:>=abc"} {
			err := build(pattern)
			require.Error(t, err, "pattern %q should be rejected", pattern)
			assert.Contains(t, err.Error(), "continue_on.output")
			assert.Contains(t, err.Error(), "numeric comparison is not supported in log patterns")
		}
	})

	t.Run("InvalidRegexp", func(t *testing.T) {
		t.Parallel()

		err := build("re:[")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "regexp is invalid")
	})

	t.Run("StepDefault", func(t *testing.T) {
		t.Parallel()

		_, err := LoadYAML(context.Background(), []byte(`
defaults:
  continue_on:
    output: ["num:>=5"]
steps:
  - command: echo hi
`))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "numeric comparison is not supported in log patterns")
	})
}

func TestBuildStepRetryPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		retryPolicy *retryPolicy
		expected    ir.RetryPolicy
		wantErr     bool
	}{
		{
			name:        "NilPolicy",
			retryPolicy: nil,
			expected:    ir.RetryPolicy{},
		},
		{
			name: "BasicPolicyWithIntValues",
			retryPolicy: &retryPolicy{
				Limit:       3,
				IntervalSec: 10,
			},
			expected: ir.RetryPolicy{
				Limit:    3,
				Interval: 10 * time.Second,
			},
		},
		{
			name: "PolicyWithStringLimit",
			retryPolicy: &retryPolicy{
				Limit:       "${RETRY_LIMIT}",
				IntervalSec: 5,
			},
			expected: ir.RetryPolicy{
				LimitStr: "${RETRY_LIMIT}",
				Interval: 5 * time.Second,
			},
		},
		{
			name: "PolicyWithExitCodes",
			retryPolicy: &retryPolicy{
				Limit:       2,
				IntervalSec: 5,
				ExitCode:    []int{1, 2, 3},
			},
			expected: ir.RetryPolicy{
				Limit:     2,
				Interval:  5 * time.Second,
				ExitCodes: []int{1, 2, 3},
			},
		},
		{
			name: "PolicyWithBackoffTrue",
			retryPolicy: &retryPolicy{
				Limit:       3,
				IntervalSec: 5,
				Backoff:     true,
			},
			expected: ir.RetryPolicy{
				Limit:    3,
				Interval: 5 * time.Second,
				Backoff:  2.0,
			},
		},
		{
			name: "PolicyWithInvalidBackoffMultiplier",
			retryPolicy: &retryPolicy{
				Limit:       3,
				IntervalSec: 5,
				Backoff:     0.5,
			},
			wantErr: true,
		},
		{
			name: "PolicyWithValidBackoffMultiplier",
			retryPolicy: &retryPolicy{
				Limit:       3,
				IntervalSec: 5,
				Backoff:     2.5,
			},
			expected: ir.RetryPolicy{
				Limit:    3,
				Interval: 5 * time.Second,
				Backoff:  2.5,
			},
		},
		{
			name: "PolicyWithMaxInterval",
			retryPolicy: &retryPolicy{
				Limit:          3,
				IntervalSec:    5,
				Backoff:        2.0,
				MaxIntervalSec: 60,
			},
			expected: ir.RetryPolicy{
				Limit:       3,
				Interval:    5 * time.Second,
				Backoff:     2.0,
				MaxInterval: 60 * time.Second,
			},
		},
		{
			name: "MissingLimit",
			retryPolicy: &retryPolicy{
				IntervalSec: 5,
			},
			wantErr: true,
		},
		{
			name: "MissingIntervalSec",
			retryPolicy: &retryPolicy{
				Limit: 3,
			},
			wantErr: true,
		},
		{
			name: "IntervalSecPastMaxDuration",
			retryPolicy: &retryPolicy{
				Limit:       3,
				IntervalSec: 10_000_000_000,
			},
			wantErr: true,
		},
		{
			name: "IntervalSecUint64PastMaxDuration",
			retryPolicy: &retryPolicy{
				Limit:       3,
				IntervalSec: uint64(10_000_000_000),
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{RetryPolicy: tt.retryPolicy}
			result, err := buildStepRetryPolicy(testStepBuildContext(), s)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepRepeatPolicy(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		repeatPolicy *repeatPolicy
		expected     ir.RepeatPolicy
		wantErr      bool
	}{
		{
			name:         "NilPolicy",
			repeatPolicy: nil,
			expected:     ir.RepeatPolicy{},
		},
		{
			name: "WhileModeWithCondition",
			repeatPolicy: &repeatPolicy{
				Repeat:      types.RepeatModeFromString("while"),
				Condition:   "test -f /tmp/flag",
				IntervalSec: types.IntOrDynamicFromInt(5),
			},
			expected: ir.RepeatPolicy{
				RepeatMode: ir.RepeatModeWhile,
				Condition:  &ir.Condition{Condition: "test -f /tmp/flag"},
				Interval:   5 * time.Second,
			},
		},
		{
			name: "UntilModeWithConditionAndExpected",
			repeatPolicy: &repeatPolicy{
				Repeat:      types.RepeatModeFromString("until"),
				Condition:   "cat /tmp/status",
				Expected:    "done",
				IntervalSec: types.IntOrDynamicFromInt(10),
			},
			expected: ir.RepeatPolicy{
				RepeatMode: ir.RepeatModeUntil,
				Condition:  &ir.Condition{Condition: "cat /tmp/status", Expected: "done"},
				Interval:   10 * time.Second,
			},
		},
		{
			name: "LegacyBooleanTrue",
			repeatPolicy: &repeatPolicy{
				Repeat:    types.RepeatModeFromBool(true),
				Condition: "test condition",
			},
			expected: ir.RepeatPolicy{
				RepeatMode: ir.RepeatModeWhile,
				Condition:  &ir.Condition{Condition: "test condition"},
			},
		},
		{
			name: "WithExitCodes",
			repeatPolicy: &repeatPolicy{
				Repeat:   types.RepeatModeFromString("while"),
				ExitCode: []int{0, 1},
			},
			expected: ir.RepeatPolicy{
				RepeatMode: ir.RepeatModeWhile,
				ExitCode:   []int{0, 1},
			},
		},
		{
			name: "WithLimit",
			repeatPolicy: &repeatPolicy{
				Repeat:    types.RepeatModeFromString("while"),
				Condition: "true",
				Limit:     types.IntOrDynamicFromInt(10),
			},
			expected: ir.RepeatPolicy{
				RepeatMode: ir.RepeatModeWhile,
				Condition:  &ir.Condition{Condition: "true"},
				Limit:      10,
			},
		},
		{
			name: "WithBackoff",
			repeatPolicy: &repeatPolicy{
				Repeat:      types.RepeatModeFromString("while"),
				Condition:   "true",
				IntervalSec: types.IntOrDynamicFromInt(5),
				Backoff:     types.BackoffValueFromFloat(2.0),
			},
			expected: ir.RepeatPolicy{
				RepeatMode: ir.RepeatModeWhile,
				Condition:  &ir.Condition{Condition: "true"},
				Interval:   5 * time.Second,
				Backoff:    2.0,
			},
		},
		{
			name: "WithMaxInterval",
			repeatPolicy: &repeatPolicy{
				Repeat:         types.RepeatModeFromString("while"),
				Condition:      "true",
				IntervalSec:    types.IntOrDynamicFromInt(5),
				Backoff:        types.BackoffValueFromFloat(2.0),
				MaxIntervalSec: types.IntOrDynamicFromInt(120),
			},
			expected: ir.RepeatPolicy{
				RepeatMode:  ir.RepeatModeWhile,
				Condition:   &ir.Condition{Condition: "true"},
				Interval:    5 * time.Second,
				Backoff:     2.0,
				MaxInterval: 120 * time.Second,
			},
		},
		{
			name: "WhileWithoutConditionOrExitCode",
			repeatPolicy: &repeatPolicy{
				Repeat: types.RepeatModeFromString("while"),
			},
			expected: ir.RepeatPolicy{
				RepeatMode: ir.RepeatModeWhile,
			},
		},
		{
			name: "UntilWithoutConditionOrExitCode",
			repeatPolicy: &repeatPolicy{
				Repeat: types.RepeatModeFromString("until"),
			},
			expected: ir.RepeatPolicy{
				RepeatMode: ir.RepeatModeUntil,
			},
		},
		{
			name: "NumericExpected",
			repeatPolicy: &repeatPolicy{
				Repeat:    types.RepeatModeFromString("until"),
				Condition: "${N}",
				Expected:  "num:>=3",
			},
			expected: ir.RepeatPolicy{
				RepeatMode: ir.RepeatModeUntil,
				Condition:  &ir.Condition{Condition: "${N}", Expected: "num:>=3"},
			},
		},
		{
			name: "NumericExpectedReference",
			repeatPolicy: &repeatPolicy{
				Repeat:    types.RepeatModeFromString("until"),
				Condition: "${N}",
				Expected:  "num:>=${threshold}",
			},
			expected: ir.RepeatPolicy{
				RepeatMode: ir.RepeatModeUntil,
				Condition:  &ir.Condition{Condition: "${N}", Expected: "num:>=${threshold}"},
			},
		},
		{
			name: "InvalidNumericExpectedInterpolated",
			repeatPolicy: &repeatPolicy{
				Repeat:    types.RepeatModeFromString("until"),
				Condition: "${N}",
				Expected:  "num:>=0.${threshold}",
			},
			wantErr: true,
		},
		{
			// An unusable pattern here used to reach runtime, where an until
			// loop with no limit repeats on it forever.
			name: "InvalidNumericExpected",
			repeatPolicy: &repeatPolicy{
				Repeat:    types.RepeatModeFromString("until"),
				Condition: "${N}",
				Expected:  "num:==3",
			},
			wantErr: true,
		},
		{
			name: "InvalidRegexpExpected",
			repeatPolicy: &repeatPolicy{
				Repeat:    types.RepeatModeFromString("until"),
				Condition: "${N}",
				Expected:  "re:[",
			},
			wantErr: true,
		},
		{
			name: "LimitWithVariableReference",
			repeatPolicy: &repeatPolicy{
				Repeat:    types.RepeatModeFromString("while"),
				Condition: "true",
				Limit:     types.IntOrDynamicFromStr("${max_rounds}"),
			},
			expected: ir.RepeatPolicy{
				RepeatMode: ir.RepeatModeWhile,
				Condition:  &ir.Condition{Condition: "true"},
				LimitStr:   "${max_rounds}",
			},
		},
		{
			name: "IntervalSecWithVariableReference",
			repeatPolicy: &repeatPolicy{
				Repeat:      types.RepeatModeFromString("while"),
				Condition:   "true",
				IntervalSec: types.IntOrDynamicFromStr("$INTERVAL"),
			},
			expected: ir.RepeatPolicy{
				RepeatMode:  ir.RepeatModeWhile,
				Condition:   &ir.Condition{Condition: "true"},
				IntervalStr: "$INTERVAL",
			},
		},
		{
			name: "MaxIntervalSecWithVariableReference",
			repeatPolicy: &repeatPolicy{
				Repeat:         types.RepeatModeFromString("while"),
				Condition:      "true",
				IntervalSec:    types.IntOrDynamicFromInt(5),
				Backoff:        types.BackoffValueFromFloat(2.0),
				MaxIntervalSec: types.IntOrDynamicFromStr("${MAX_INTERVAL}"),
			},
			expected: ir.RepeatPolicy{
				RepeatMode:     ir.RepeatModeWhile,
				Condition:      &ir.Condition{Condition: "true"},
				Interval:       5 * time.Second,
				Backoff:        2.0,
				MaxIntervalStr: "${MAX_INTERVAL}",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{RepeatPolicy: tt.repeatPolicy}
			result, err := buildStepRepeatPolicy(testStepBuildContext(), s)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepSignalOnStop(t *testing.T) {
	t.Parallel()

	sigTerm := "SIGTERM"
	sigKill := "SIGKILL"
	sigInt := "SIGINT"
	invalid := "INVALID"

	tests := []struct {
		name         string
		signalOnStop *string
		expected     string
		wantErr      bool
	}{
		{name: "Nil", signalOnStop: nil, expected: ""},
		{name: "SIGTERM", signalOnStop: &sigTerm, expected: "SIGTERM"},
		{name: "SIGKILL", signalOnStop: &sigKill, expected: "SIGKILL"},
		{name: "SIGINT", signalOnStop: &sigInt, expected: "SIGINT"},
		{name: "InvalidSignal", signalOnStop: &invalid, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{SignalOnStop: tt.signalOnStop}
			result, err := buildStepSignalOnStop(testStepBuildContext(), s)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{name: "SimpleVariable", input: "MY_VAR", expected: "MY_VAR"},
		{name: "WithDollarPrefix", input: "$MY_VAR", expected: "MY_VAR"},
		{name: "Trimmed", input: "  OUTPUT  ", expected: "OUTPUT"},
		{name: "Empty", input: "", expected: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Output: tt.input}
			result, err := buildStepOutput(testStepBuildContext(), s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepEnvs(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		env      types.EnvValue
		expected []string
	}{
		{
			name:     "SingleEnv",
			env:      envValueMap(map[string]string{"KEY": "value"}),
			expected: []string{"KEY=value"},
		},
		{
			name:     "Empty",
			env:      types.EnvValue{},
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Env: tt.env}
			result, err := buildStepEnvs(testStepBuildContext(), s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		command          any
		expectedScript   string
		expectedCommands []ir.CommandEntry
		wantErr          bool
	}{
		{
			name:    "NilCommand",
			command: nil,
		},
		{
			name:    "SimpleStringCommand",
			command: "echo hello",
			expectedCommands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"hello"}, CmdWithArgs: "echo hello"},
			},
		},
		{
			name:           "MultilineCommandBecomesScript",
			command:        "echo hello\necho world",
			expectedScript: "echo hello\necho world",
		},
		{
			name:           "MultilineCommandPreservesBoundaryWhitespace",
			command:        "\n  echo hello  \n",
			expectedScript: "\n  echo hello  \n",
		},
		{
			name:    "EmptyStringCommand",
			command: "   ",
			wantErr: true,
		},
		{
			name:    "InvalidType",
			command: 123,
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Command: tt.command}
			result := &ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: make(map[string]any)}}
			err := buildStepCommand(testStepBuildContext(), s, result)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expectedScript, result.Script)
			assert.Equal(t, tt.expectedCommands, result.Commands)
			// Legacy fields should NOT be populated by build functions
			assert.Empty(t, result.Command)
			assert.Nil(t, result.Args)
			assert.Empty(t, result.CmdWithArgs)
		})
	}
}

func TestBuildStepCommand_MultilineHarnessPromptStaysCommand(t *testing.T) {
	t.Parallel()

	s := &step{Command: "hey\nyou"}
	result := &ir.Step{
		ExecutorConfig: ir.ExecutorConfig{
			Type:   "harness",
			Config: map[string]any{"provider": "passthrough"},
		},
	}

	err := buildStepCommand(testStepBuildContext(), s, result)
	require.NoError(t, err)
	assert.Empty(t, result.Script)
	assert.Equal(t, []ir.CommandEntry{
		{CmdWithArgs: "hey\nyou"},
	}, result.Commands)
}

func TestBuildStepCommand_MultipleCommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		command          any
		expectedCommands []ir.CommandEntry
		wantErr          bool
	}{
		{
			name:    "SingleCommandInArray",
			command: []any{"echo hello"},
			expectedCommands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"hello"}, CmdWithArgs: "echo hello"},
			},
		},
		{
			name:    "TwoSimpleCommands",
			command: []any{"echo hello", "echo world"},
			expectedCommands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"hello"}, CmdWithArgs: "echo hello"},
				{Command: "echo", Args: []string{"world"}, CmdWithArgs: "echo world"},
			},
		},
		{
			name:    "MultipleCommandsWithArgs",
			command: []any{"npm install", "npm run build", "npm test"},
			expectedCommands: []ir.CommandEntry{
				{Command: "npm", Args: []string{"install"}, CmdWithArgs: "npm install"},
				{Command: "npm", Args: []string{"run", "build"}, CmdWithArgs: "npm run build"},
				{Command: "npm", Args: []string{"test"}, CmdWithArgs: "npm test"},
			},
		},
		{
			name:    "CommandsWithQuotedArgs",
			command: []any{`echo "hello world"`, `grep "search term"`},
			expectedCommands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"hello world"}, CmdWithArgs: `echo "hello world"`},
				{Command: "grep", Args: []string{"search term"}, CmdWithArgs: `grep "search term"`},
			},
		},
		{
			name:    "CommandsWithPipes",
			command: []any{"ls -la", "cat file.txt | grep pattern"},
			expectedCommands: []ir.CommandEntry{
				{Command: "ls", Args: []string{"-la"}, CmdWithArgs: "ls -la"},
				{Command: "cat", Args: []string{"file.txt", "|", "grep", "pattern"}, CmdWithArgs: "cat file.txt | grep pattern"},
			},
		},
		{
			name:    "SimpleCommandsNoArgs",
			command: []any{"pwd", "whoami", "date"},
			expectedCommands: []ir.CommandEntry{
				{Command: "pwd", Args: []string{}, CmdWithArgs: "pwd"},
				{Command: "whoami", Args: []string{}, CmdWithArgs: "whoami"},
				{Command: "date", Args: []string{}, CmdWithArgs: "date"},
			},
		},
		{
			name:    "EmptyArrayCommand",
			command: []any{},
			wantErr: true,
		},
		{
			name:    "ArrayWithOnlyEmptyStrings",
			command: []any{"", "   ", ""},
			wantErr: true,
		},
		{
			name:    "ArrayWithMixedEmptyAndValid",
			command: []any{"", "echo hello", "   "},
			expectedCommands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"hello"}, CmdWithArgs: "echo hello"},
			},
		},
		{
			name:    "NonStringElementsConverted",
			command: []any{123, true, 45.6},
			expectedCommands: []ir.CommandEntry{
				{Command: "123", Args: []string{}, CmdWithArgs: "123"},
				{Command: "true", Args: []string{}, CmdWithArgs: "true"},
				{Command: "45.6", Args: []string{}, CmdWithArgs: "45.6"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Command: tt.command}
			result := &ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: make(map[string]any)}}
			err := buildStepCommand(testStepBuildContext(), s, result)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)

			// Verify Commands slice
			require.Equal(t, len(tt.expectedCommands), len(result.Commands), "Commands count mismatch")
			for i, expected := range tt.expectedCommands {
				assert.Equal(t, expected.Command, result.Commands[i].Command, "Command[%d].Command mismatch", i)
				assert.Equal(t, expected.Args, result.Commands[i].Args, "Command[%d].Args mismatch", i)
				assert.Equal(t, expected.CmdWithArgs, result.Commands[i].CmdWithArgs, "Command[%d].CmdWithArgs mismatch", i)
			}

			// Legacy fields should NOT be populated by build functions
			assert.Empty(t, result.Command)
			assert.Nil(t, result.Args)
			assert.Empty(t, result.CmdWithArgs)
		})
	}
}

func TestBuildSingleCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name            string
		command         string
		expectedCommand string
		expectedArgs    []string
		expectedScript  string
		wantErr         bool
	}{
		{
			name:            "SimpleCommand",
			command:         "echo hello",
			expectedCommand: "echo",
			expectedArgs:    []string{"hello"},
		},
		{
			name:            "CommandWithMultipleArgs",
			command:         "python script.py --arg1 value1 --arg2 value2",
			expectedCommand: "python",
			expectedArgs:    []string{"script.py", "--arg1", "value1", "--arg2", "value2"},
		},
		{
			name:            "CommandWithQuotes",
			command:         `echo "hello world"`,
			expectedCommand: "echo",
			expectedArgs:    []string{"hello world"},
		},
		{
			name:           "MultilineBecomesScript",
			command:        "echo line1\necho line2",
			expectedScript: "echo line1\necho line2",
		},
		{
			name:           "MultilinePreservesBoundaryWhitespace",
			command:        "  echo line1\n echo line2\n",
			expectedScript: "  echo line1\n echo line2\n",
		},
		{
			name:            "CommandOnly",
			command:         "pwd",
			expectedCommand: "pwd",
			expectedArgs:    []string{},
		},
		{
			name:    "EmptyCommand",
			command: "",
			wantErr: true,
		},
		{
			name:    "WhitespaceOnly",
			command: "   \t  ",
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := &ir.Step{}
			err := buildSingleCommand(tt.command, result)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expectedScript, result.Script)

			// Legacy fields should NOT be populated
			assert.Empty(t, result.Command)
			assert.Nil(t, result.Args)

			// For non-script commands, Commands should be populated
			if tt.expectedScript == "" {
				require.Len(t, result.Commands, 1)
				assert.Equal(t, tt.expectedCommand, result.Commands[0].Command)
				assert.Equal(t, tt.expectedArgs, result.Commands[0].Args)
				assert.Equal(t, tt.command, result.Commands[0].CmdWithArgs)
			}
		})
	}
}

func TestBuildMultipleCommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name             string
		commands         []any
		expectedCommands []ir.CommandEntry
		wantErr          bool
	}{
		{
			name:     "BasicCommands",
			commands: []any{"echo foo", "echo bar"},
			expectedCommands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"foo"}, CmdWithArgs: "echo foo"},
				{Command: "echo", Args: []string{"bar"}, CmdWithArgs: "echo bar"},
			},
		},
		{
			name:     "EmptyArray",
			commands: []any{},
			wantErr:  true,
		},
		{
			name:     "AllEmpty",
			commands: []any{"", "", ""},
			wantErr:  true,
		},
		{
			name:     "SkipsEmptyPreservesValid",
			commands: []any{"", "valid command", ""},
			expectedCommands: []ir.CommandEntry{
				{Command: "valid", Args: []string{"command"}, CmdWithArgs: "valid command"},
			},
		},
		{
			name:     "AcceptsSingleKeyMap",
			commands: []any{"echo hello", map[string]any{"key": "value"}},
			expectedCommands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"hello"}, CmdWithArgs: "echo hello"},
				{Command: "key:", Args: []string{"value"}, CmdWithArgs: "key: value"},
			},
		},
		{
			name:     "RejectsMultiKeyMap",
			commands: []any{"echo hello", map[string]any{"key1": "val1", "key2": "val2"}},
			wantErr:  true,
		},
		{
			name:     "RejectsNestedArray",
			commands: []any{"echo hello", []string{"nested"}},
			wantErr:  true,
		},
		{
			name:     "AcceptsPrimitiveTypes",
			commands: []any{"echo", 123, true, 45.6},
			expectedCommands: []ir.CommandEntry{
				{Command: "echo", Args: []string{}, CmdWithArgs: "echo"},
				{Command: "123", Args: []string{}, CmdWithArgs: "123"},
				{Command: "true", Args: []string{}, CmdWithArgs: "true"},
				{Command: "45.6", Args: []string{}, CmdWithArgs: "45.6"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := &ir.Step{}
			err := buildMultipleCommands(tt.commands, result)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			require.Equal(t, len(tt.expectedCommands), len(result.Commands))
			for i, expected := range tt.expectedCommands {
				assert.Equal(t, expected.Command, result.Commands[i].Command)
				assert.Equal(t, expected.Args, result.Commands[i].Args)
				assert.Equal(t, expected.CmdWithArgs, result.Commands[i].CmdWithArgs)
			}
		})
	}
}

func TestStepHasMultipleCommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		step     *ir.Step
		expected bool
	}{
		{
			name:     "NoCommands",
			step:     &ir.Step{},
			expected: false,
		},
		{
			name: "SingleCommandInCommands",
			step: &ir.Step{
				Commands: []ir.CommandEntry{
					{Command: "echo", Args: []string{"hello"}},
				},
			},
			expected: false, // Single command = not multiple
		},
		{
			name: "HasMultipleCommands",
			step: &ir.Step{
				Commands: []ir.CommandEntry{
					{Command: "echo", Args: []string{"hello"}},
					{Command: "echo", Args: []string{"world"}},
				},
			},
			expected: true,
		},
		{
			name: "EmptyCommandsSlice",
			step: &ir.Step{
				Commands: []ir.CommandEntry{},
			},
			expected: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, tt.step.HasMultipleCommands())
		})
	}
}

func TestBuildStepExecutor(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		step     *step
		ctx      stepBuildContext
		expected ir.ExecutorConfig
		wantErr  bool
	}{
		{
			name:     "NoType",
			step:     &step{},
			ctx:      testStepBuildContext(),
			expected: ir.ExecutorConfig{Config: make(map[string]any)},
		},
		{
			name:     "TypeField",
			step:     &step{Type: "http"},
			ctx:      testStepBuildContext(),
			expected: ir.ExecutorConfig{Type: "http", Config: make(map[string]any)},
		},
		{
			name: "SFTPTypeAndWith",
			step: &step{
				Type: "sftp",
				With: map[string]any{
					"source":      "./backup.tar.gz",
					"destination": "/srv/backups/backup.tar.gz",
				},
			},
			ctx: testStepBuildContext(),
			expected: ir.ExecutorConfig{
				Type: "sftp",
				Config: map[string]any{
					"source":      "./backup.tar.gz",
					"destination": "/srv/backups/backup.tar.gz",
				},
			},
		},
		{
			name: "TypeAndWith",
			step: &step{
				Type: "docker",
				With: map[string]any{
					"image": "alpine:latest",
				},
			},
			ctx: testStepBuildContext(),
			expected: ir.ExecutorConfig{
				Type:   "docker",
				Config: map[string]any{"image": "alpine:latest"},
			},
		},
		{
			name: "TypeAndLegacyConfig",
			step: &step{
				Type: "docker",
				Config: map[string]any{
					"image": "alpine:latest",
				},
			},
			ctx: testStepBuildContext(),
			expected: ir.ExecutorConfig{
				Type:   "docker",
				Config: map[string]any{"image": "alpine:latest"},
			},
		},
		{
			name: "RejectWithAndLegacyConfig",
			step: &step{
				Type:   "docker",
				With:   map[string]any{"image": "alpine:latest"},
				Config: map[string]any{"image": "busybox:latest"},
			},
			ctx:     testStepBuildContext(),
			wantErr: true,
		},
		{
			name: "InheritsContainerExecutor",
			step: &step{},
			ctx: stepBuildContext{
				buildContext: testBuildContext(),
				dag:          &ir.DAG{Container: &ir.Container{Image: "alpine"}},
			},
			expected: ir.ExecutorConfig{Type: "container", Config: make(map[string]any)},
		},
		{
			name: "InheritsSSHExecutor",
			step: &step{},
			ctx: stepBuildContext{
				buildContext: testBuildContext(),
				dag:          &ir.DAG{SSH: &ir.SSHConfig{Host: "example.com"}},
			},
			expected: ir.ExecutorConfig{Type: "ssh", Config: make(map[string]any)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := &ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: make(map[string]any)}}
			err := buildStepExecutor(tt.ctx, tt.step, result)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected.Type, result.ExecutorConfig.Type)
			assert.Equal(t, tt.expected.Config, result.ExecutorConfig.Config)
		})
	}
}

func TestBuildStepParamsField(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		params     any
		wantEmpty  bool
		wantParams map[string]string
	}{
		{
			name:      "NilParams",
			params:    nil,
			wantEmpty: true,
		},
		{
			name: "ParamsAsMap",
			params: map[string]any{
				"repository": "myorg/myrepo",
				"ref":        "main",
				"token":      "secret123",
			},
			wantParams: map[string]string{
				"repository": "myorg/myrepo",
				"ref":        "main",
				"token":      "secret123",
			},
		},
		{
			name:   "ParamsAsString",
			params: "go-version=1.21 cache=true",
			wantParams: map[string]string{
				"go-version": "1.21",
				"cache":      "true",
			},
		},
		{
			name: "ParamsWithNumbers",
			params: map[string]any{
				"timeout": 300,
				"retries": 3,
				"enabled": true,
			},
			wantParams: map[string]string{
				"timeout": "300",
				"retries": "3",
				"enabled": "true",
			},
		},
		{
			name:       "EmptyMap",
			params:     map[string]any{},
			wantParams: map[string]string{},
		},
		{
			name:   "ParamsWithQuotedValues",
			params: `message="hello world" count="42"`,
			wantParams: map[string]string{
				"message": "hello world",
				"count":   "42",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := &step{Params: tt.params}
			result := &ir.Step{}
			err := buildStepParamsField(testStepBuildContext(), s, result)
			require.NoError(t, err)

			if tt.wantEmpty {
				assert.True(t, result.Params.IsEmpty())
				return
			}

			params, err := result.Params.AsStringMap()
			require.NoError(t, err)
			if len(tt.wantParams) == 0 {
				assert.Empty(t, params)
			} else {
				for k, v := range tt.wantParams {
					assert.Equal(t, v, params[k])
				}
			}
		})
	}
}

func TestBuildStepParallel(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		parallel any
		expected *ir.ParallelConfig
		wantErr  bool
	}{
		{
			name:     "NilParallel",
			parallel: nil,
			expected: nil,
		},
		{
			name:     "StringVariableReference",
			parallel: "${ITEMS}",
			expected: &ir.ParallelConfig{Variable: "${ITEMS}", MaxConcurrent: ir.DefaultMaxConcurrent},
		},
		{
			name:     "StaticArrayOfStrings",
			parallel: []any{"item1", "item2", "item3"},
			expected: &ir.ParallelConfig{
				Items: []ir.ParallelItem{
					{Value: "item1"},
					{Value: "item2"},
					{Value: "item3"},
				},
				MaxConcurrent: ir.DefaultMaxConcurrent,
			},
		},
		{
			name:     "ArrayOfNumbers",
			parallel: []any{1, 2, 3},
			expected: &ir.ParallelConfig{
				Items: []ir.ParallelItem{
					{Value: "1"},
					{Value: "2"},
					{Value: "3"},
				},
				MaxConcurrent: ir.DefaultMaxConcurrent,
			},
		},
		{
			name: "ArrayOfObjects",
			parallel: []any{
				map[string]any{"name": "first", "value": 100},
				map[string]any{"name": "second", "value": 200},
			},
			expected: &ir.ParallelConfig{
				Items: []ir.ParallelItem{
					{Params: map[string]string{"name": "first", "value": "100"}},
					{Params: map[string]string{"name": "second", "value": "200"}},
				},
				MaxConcurrent: ir.DefaultMaxConcurrent,
			},
		},
		{
			name: "ObjectConfigWithItemsArray",
			parallel: map[string]any{
				"items":          []any{"a", "b"},
				"max_concurrent": 5,
			},
			expected: &ir.ParallelConfig{
				Items: []ir.ParallelItem{
					{Value: "a"},
					{Value: "b"},
				},
				MaxConcurrent: 5,
			},
		},
		{
			name: "ObjectConfigWithVariableReference",
			parallel: map[string]any{
				"items":          "${MY_ITEMS}",
				"max_concurrent": 3,
			},
			expected: &ir.ParallelConfig{
				Variable:      "${MY_ITEMS}",
				MaxConcurrent: 3,
			},
		},
		{
			name: "MaxConcurrentAsInt64",
			parallel: map[string]any{
				"items":          "${ITEMS}",
				"max_concurrent": int64(10),
			},
			expected: &ir.ParallelConfig{
				Variable:      "${ITEMS}",
				MaxConcurrent: 10,
			},
		},
		{
			name: "InvalidMaxConcurrentAsFloat64",
			parallel: map[string]any{
				"items":          "${ITEMS}",
				"max_concurrent": float64(7),
			},
			wantErr: true,
		},
		{
			name:     "InvalidType",
			parallel: 123,
			wantErr:  true,
		},
		{
			name: "InvalidItemsType",
			parallel: map[string]any{
				"items": 123,
			},
			wantErr: true,
		},
		{
			name: "InvalidMaxConcurrentType",
			parallel: map[string]any{
				"items":          "${ITEMS}",
				"max_concurrent": "invalid",
			},
			wantErr: true,
		},
		{
			name:     "InvalidItemValue_NestedArray",
			parallel: []any{[]any{"nested", "array"}},
			wantErr:  true,
		},
		{
			name: "ObjectItemWithBool",
			parallel: []any{
				map[string]any{"name": "test", "enabled": true},
			},
			expected: &ir.ParallelConfig{
				Items: []ir.ParallelItem{
					{Params: map[string]string{"name": "test", "enabled": "true"}},
				},
				MaxConcurrent: ir.DefaultMaxConcurrent,
			},
		},
		{
			name: "ObjectItemWithFloat",
			parallel: []any{
				map[string]any{"name": "test", "rate": 3.14},
			},
			expected: &ir.ParallelConfig{
				Items: []ir.ParallelItem{
					{Params: map[string]string{"name": "test", "rate": "3.14"}},
				},
				MaxConcurrent: ir.DefaultMaxConcurrent,
			},
		},
		{
			name: "InvalidObjectParamType_NestedMap",
			parallel: []any{
				map[string]any{"name": "test", "nested": map[string]any{"key": "value"}},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Parallel: tt.parallel}
			result := &ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: make(map[string]any)}}
			err := buildStepParallel(testStepBuildContext(), s, result)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, result.Parallel)
		})
	}
}

func TestBuildStepSubDAG(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		step     *step
		expected *ir.SubDAG
	}{
		{
			name:     "NoSubDAG",
			step:     &step{},
			expected: nil,
		},
		{
			name:     "SimpleCall",
			step:     &step{Call: "other-dag"},
			expected: &ir.SubDAG{Name: "other-dag", Params: ""},
		},
		{
			name: "CallWithParams",
			step: &step{
				Call:   "other-dag",
				Params: map[string]any{"key": "value"},
			},
			expected: &ir.SubDAG{Name: "other-dag", Params: `key="value"`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := &ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: make(map[string]any)}}
			err := buildStepSubDAG(testStepBuildContext(), tt.step, result)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result.SubDAG)
		})
	}
}

func TestParseParallelItems(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		items    []any
		expected []ir.ParallelItem
		wantErr  bool
	}{
		{
			name:  "StringItems",
			items: []any{"a", "b", "c"},
			expected: []ir.ParallelItem{
				{Value: "a"},
				{Value: "b"},
				{Value: "c"},
			},
		},
		{
			name:  "NumericItems",
			items: []any{1, 2.5, int64(3)},
			expected: []ir.ParallelItem{
				{Value: "1"},
				{Value: "2.5"},
				{Value: "3"},
			},
		},
		{
			name: "ObjectItems",
			items: []any{
				map[string]any{"name": "item1", "count": 5},
				map[string]any{"name": "item2", "count": 10},
			},
			expected: []ir.ParallelItem{
				{Params: map[string]string{"name": "item1", "count": "5"}},
				{Params: map[string]string{"name": "item2", "count": "10"}},
			},
		},
		{
			name:    "InvalidItemType",
			items:   []any{[]string{"nested", "array"}},
			wantErr: true,
		},
		{
			name: "InvalidParamValueType",
			items: []any{
				map[string]any{"nested": []string{"array"}},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := parseParallelItems(tt.items)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestBuildStepContainer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    *container
		expected *ir.Container
		wantErr  bool
	}{
		{
			name:     "Nil",
			input:    nil,
			expected: nil,
		},
		{
			name:    "MissingImage",
			input:   &container{},
			wantErr: true,
		},
		{
			name: "BasicContainer",
			input: &container{
				Image: "alpine:latest",
			},
			expected: &ir.Container{
				Image:      "alpine:latest",
				PullPolicy: ir.PullPolicyMissing,
			},
		},
		{
			name: "FullContainerConfig",
			input: &container{
				Name:          "my-step-container",
				Image:         "golang:1.22",
				PullPolicy:    "always",
				Volumes:       []string{"./src:/app"},
				User:          "1000",
				WorkingDir:    "/app",
				Platform:      "linux/amd64",
				Ports:         []string{"8080:8080"},
				Network:       "host",
				KeepContainer: false,
				Startup:       "entrypoint",
				Command:       []string{"go", "build"},
				WaitFor:       "running",
				LogPattern:    "ready",
				RestartPolicy: "no",
			},
			expected: &ir.Container{
				Name:          "my-step-container",
				Image:         "golang:1.22",
				PullPolicy:    ir.PullPolicyAlways,
				Volumes:       []string{"./src:/app"},
				User:          "1000",
				WorkingDir:    "/app",
				Platform:      "linux/amd64",
				Ports:         []string{"8080:8080"},
				Network:       "host",
				KeepContainer: false,
				Startup:       ir.StartupEntrypoint,
				Command:       []string{"go", "build"},
				WaitFor:       ir.WaitForRunning,
				LogPattern:    "ready",
				RestartPolicy: "no",
			},
		},
		{
			name: "ContainerWithEnvAsMap",
			input: &container{
				Image: "node:20",
				Env:   map[string]any{"NODE_ENV": "production"},
			},
			expected: &ir.Container{
				Image:      "node:20",
				PullPolicy: ir.PullPolicyMissing,
				Env:        []string{"NODE_ENV=production"},
			},
		},
		{
			name: "ContainerWithVolumes",
			input: &container{
				Image:   "postgres:16",
				Volumes: []string{"./data:/var/lib/postgresql/data", "/tmp:/tmp:ro"},
			},
			expected: &ir.Container{
				Image:      "postgres:16",
				PullPolicy: ir.PullPolicyMissing,
				Volumes:    []string{"./data:/var/lib/postgresql/data", "/tmp:/tmp:ro"},
			},
		},
		{
			name: "PullPolicyNever",
			input: &container{
				Image:      "myimage:local",
				PullPolicy: "never",
			},
			expected: &ir.Container{
				Image:      "myimage:local",
				PullPolicy: ir.PullPolicyNever,
			},
		},
		{
			name: "PullPolicyMissing",
			input: &container{
				Image:      "alpine:3.18",
				PullPolicy: "missing",
			},
			expected: &ir.Container{
				Image:      "alpine:3.18",
				PullPolicy: ir.PullPolicyMissing,
			},
		},
		{
			name: "PullPolicyFallback",
			input: &container{
				Image:      "alpine:3.18",
				PullPolicy: "fallback",
			},
			expected: &ir.Container{
				Image:      "alpine:3.18",
				PullPolicy: ir.PullPolicyFallback,
			},
		},
		{
			name: "RuntimeDefaultsToDocker",
			input: &container{
				Image: "alpine:3.18",
			},
			expected: &ir.Container{
				Image:      "alpine:3.18",
				PullPolicy: ir.PullPolicyMissing,
			},
		},
		{
			name: "ContainerWithEnvFile",
			input: &container{
				Image:   "alpine:3.18",
				EnvFile: stringOrArrayList([]string{".env", ".env.local"}),
			},
			expected: &ir.Container{
				Image:      "alpine:3.18",
				PullPolicy: ir.PullPolicyMissing,
				EnvFile:    []string{".env", ".env.local"},
			},
		},
		{
			name: "ExecModeContainerWithEnvFile",
			input: &container{
				Exec:    "existing-container",
				EnvFile: stringOrArray(".env"),
			},
			expected: &ir.Container{
				Exec:    "existing-container",
				EnvFile: []string{".env"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := &step{Container: tt.input}
			result := &ir.Step{}
			err := buildStepContainer(testStepBuildContext(), s, result)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected, result.Container)
		})
	}

}

func TestValidateMultipleCommands(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		executorType string
		commands     []ir.CommandEntry
		wantErr      bool
	}{
		// Single command - should always pass
		{
			name:         "SingleCommand_NoExecutorType",
			executorType: "",
			commands:     []ir.CommandEntry{{Command: "echo", Args: []string{"hello"}}},
			wantErr:      false,
		},
		{
			name:         "SingleCommand_JQExecutor",
			executorType: "jq",
			commands:     []ir.CommandEntry{{Command: ".foo"}},
			wantErr:      false,
		},
		// Multiple commands - should pass for multi-command executors
		{
			name:         "MultipleCommands_NoExecutorType",
			executorType: "",
			commands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"hello"}},
				{Command: "echo", Args: []string{"world"}},
			},
			wantErr: false,
		},
		{
			name:         "MultipleCommands_ShellExecutor",
			executorType: "shell",
			commands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"hello"}},
				{Command: "echo", Args: []string{"world"}},
			},
			wantErr: false,
		},
		{
			name:         "MultipleCommands_CommandExecutor",
			executorType: "command",
			commands: []ir.CommandEntry{
				{Command: "npm", Args: []string{"install"}},
				{Command: "npm", Args: []string{"run", "build"}},
			},
			wantErr: false,
		},
		{
			name:         "MultipleCommands_DockerExecutor",
			executorType: "docker",
			commands: []ir.CommandEntry{
				{Command: "apt-get", Args: []string{"update"}},
				{Command: "apt-get", Args: []string{"install", "curl"}},
			},
			wantErr: false,
		},
		{
			name:         "MultipleCommands_ContainerExecutor",
			executorType: "container",
			commands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"hello"}},
				{Command: "echo", Args: []string{"world"}},
			},
			wantErr: false,
		},
		{
			name:         "MultipleCommands_SSHExecutor",
			executorType: "ssh",
			commands: []ir.CommandEntry{
				{Command: "ls", Args: []string{"-la"}},
				{Command: "pwd"},
			},
			wantErr: false,
		},
		// Multiple commands - should fail for single-command executors
		{
			name:         "MultipleCommands_JQExecutor",
			executorType: "jq",
			commands: []ir.CommandEntry{
				{Command: ".foo"},
				{Command: ".bar"},
			},
			wantErr: true,
		},
		{
			name:         "MultipleCommands_HTTPExecutor",
			executorType: "http",
			commands: []ir.CommandEntry{
				{Command: "GET", Args: []string{"https://example.com"}},
				{Command: "POST", Args: []string{"https://example.com"}},
			},
			wantErr: true,
		},
		{
			name:         "MultipleCommands_KubernetesExecutor",
			executorType: "kubernetes",
			commands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"hello"}},
				{Command: "echo", Args: []string{"world"}},
			},
			wantErr: true,
		},
		{
			name:         "MultipleCommands_K8sExecutor",
			executorType: "k8s",
			commands: []ir.CommandEntry{
				{Command: "echo", Args: []string{"hello"}},
				{Command: "echo", Args: []string{"world"}},
			},
			wantErr: true,
		},
		{
			name:         "MultipleCommands_ArchiveExecutor",
			executorType: "archive",
			commands: []ir.CommandEntry{
				{Command: "extract"},
				{Command: "list"},
			},
			wantErr: true,
		},
		{
			name:         "MultipleCommands_MailExecutor",
			executorType: "mail",
			commands: []ir.CommandEntry{
				{Command: "send"},
				{Command: "another"},
			},
			wantErr: true,
		},
		{
			name:         "MultipleCommands_DAGExecutor",
			executorType: "dag",
			commands: []ir.CommandEntry{
				{Command: "dag1"},
				{Command: "dag2"},
			},
			wantErr: true,
		},
		{
			name:         "MultipleCommands_ParallelExecutor",
			executorType: "parallel",
			commands: []ir.CommandEntry{
				{Command: "task1"},
				{Command: "task2"},
			},
			wantErr: true,
		},
		// Empty commands - should always pass
		{
			name:         "NoCommands_JQExecutor",
			executorType: "jq",
			commands:     nil,
			wantErr:      false,
		},
		{
			name:         "EmptyCommands_HTTPExecutor",
			executorType: "http",
			commands:     []ir.CommandEntry{},
			wantErr:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := &ir.Step{
				Commands: tt.commands,
				ExecutorConfig: ir.ExecutorConfig{
					Type: tt.executorType,
				},
			}
			err := validateMultipleCommands(result)

			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), `action "`+tt.executorType+`" supports only one command`)
				assert.NotContains(t, err.Error(), "action does not support multiple commands")
				assert.NotContains(t, err.Error(), "executor")
				assert.True(t, errors.Is(err, ErrExecutorDoesNotSupportMultipleCmd))
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateScript(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		executorType string
		script       string
		wantErr      bool
	}{
		// Executors that support script
		{
			name:         "ScriptWithCommandExecutor",
			executorType: "command",
			script:       "echo hello",
			wantErr:      false,
		},
		{
			name:         "ScriptWithShellExecutor",
			executorType: "shell",
			script:       "echo hello",
			wantErr:      false,
		},
		{
			name:         "ScriptWithDockerExecutor",
			executorType: "docker",
			script:       "echo hello",
			wantErr:      true, // Docker doesn't use step.Script field
		},
		{
			name:         "ScriptWithJQExecutor",
			executorType: "jq",
			script:       `{"key": "value"}`,
			wantErr:      false,
		},
		{
			name:         "ScriptWithHTTPExecutor",
			executorType: "http",
			script:       `{"body": "data"}`,
			wantErr:      false,
		},
		// Executors that do not support script
		{
			name:         "ScriptWithSSHExecutor",
			executorType: "ssh",
			script:       "echo hello",
			wantErr:      true,
		},
		{
			name:         "ScriptWithMailExecutor",
			executorType: "mail",
			script:       "echo hello",
			wantErr:      true,
		},
		{
			name:         "ScriptWithArchiveExecutor",
			executorType: "archive",
			script:       "echo hello",
			wantErr:      true,
		},
		// Empty script - should always pass
		{
			name:         "EmptyScriptWithSSHExecutor",
			executorType: "ssh",
			script:       "",
			wantErr:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := &ir.Step{
				Script: tt.script,
				ExecutorConfig: ir.ExecutorConfig{
					Type: tt.executorType,
				},
			}
			err := validateScript(result)

			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "does not support script field")
				assert.Contains(t, err.Error(), tt.executorType)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateShell(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		executorType string
		shell        string
		wantErr      bool
	}{
		// Executors that support shell
		{
			name:         "ShellWithCommandExecutor",
			executorType: "command",
			shell:        "/bin/bash",
			wantErr:      false,
		},
		{
			name:         "ShellWithDockerExecutor",
			executorType: "docker",
			shell:        "/bin/sh",
			wantErr:      true, // Docker doesn't use step.Shell field
		},
		{
			name:         "ShellWithSSHExecutor",
			executorType: "ssh",
			shell:        "/bin/bash",
			wantErr:      false, // SSH now supports step.Shell field
		},
		// Executors that do not support shell
		{
			name:         "ShellWithJQExecutor",
			executorType: "jq",
			shell:        "/bin/bash",
			wantErr:      true,
		},
		{
			name:         "ShellWithHTTPExecutor",
			executorType: "http",
			shell:        "/bin/bash",
			wantErr:      true,
		},
		{
			name:         "ShellWithKubernetesExecutor",
			executorType: "kubernetes",
			shell:        "/bin/bash",
			wantErr:      true,
		},
		{
			name:         "ShellWithK8sExecutor",
			executorType: "k8s",
			shell:        "/bin/bash",
			wantErr:      true,
		},
		{
			name:         "ShellWithMailExecutor",
			executorType: "mail",
			shell:        "/bin/bash",
			wantErr:      true,
		},
		// Empty shell - should always pass
		{
			name:         "EmptyShellWithJQExecutor",
			executorType: "jq",
			shell:        "",
			wantErr:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := &ir.Step{
				Shell: tt.shell,
				ExecutorConfig: ir.ExecutorConfig{
					Type: tt.executorType,
				},
			}
			err := validateShell(result)

			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "does not support shell configuration")
				assert.Contains(t, err.Error(), tt.executorType)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateStdin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		executorType string
		stdin        string
		wantErr      bool
	}{
		// Executors that support stdin
		{
			name:         "StdinWithDefaultExecutor",
			executorType: "",
			stdin:        "data.txt",
			wantErr:      false,
		},
		{
			name:         "StdinWithCommandExecutor",
			executorType: "command",
			stdin:        "data.txt",
			wantErr:      false,
		},
		{
			name:         "StdinWithShellExecutor",
			executorType: "shell",
			stdin:        "data.txt",
			wantErr:      false,
		},
		// Executors that do not support stdin
		{
			name:         "StdinWithDockerExecutor",
			executorType: "docker",
			stdin:        "data.txt",
			wantErr:      true,
		},
		{
			name:         "StdinWithSSHExecutor",
			executorType: "ssh",
			stdin:        "data.txt",
			wantErr:      true,
		},
		{
			name:         "StdinWithHTTPExecutor",
			executorType: "http",
			stdin:        "data.txt",
			wantErr:      true,
		},
		// Empty stdin - should always pass
		{
			name:         "EmptyStdinWithSSHExecutor",
			executorType: "ssh",
			stdin:        "",
			wantErr:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := &ir.Step{
				Stdin: tt.stdin,
				ExecutorConfig: ir.ExecutorConfig{
					Type: tt.executorType,
				},
			}
			err := validateStdin(result)

			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "does not support stdin field")
				assert.Contains(t, err.Error(), tt.executorType)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateContainer(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		executorType string
		container    *ir.Container
		wantErr      bool
	}{
		// Executors that support container
		{
			name:         "ContainerWithDockerExecutor",
			executorType: "docker",
			container:    &ir.Container{Image: "alpine"},
			wantErr:      false,
		},
		// Executors that do not support container
		{
			name:         "ContainerWithSSHExecutor",
			executorType: "ssh",
			container:    &ir.Container{Image: "alpine"},
			wantErr:      true,
		},
		{
			name:         "ContainerWithCommandExecutor",
			executorType: "command",
			container:    &ir.Container{Image: "alpine"},
			wantErr:      true,
		},
		{
			name:         "ContainerWithJQExecutor",
			executorType: "jq",
			container:    &ir.Container{Image: "alpine"},
			wantErr:      true,
		},
		// Nil container - should always pass
		{
			name:         "NilContainerWithSSHExecutor",
			executorType: "ssh",
			container:    nil,
			wantErr:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := &ir.Step{
				Container: tt.container,
				ExecutorConfig: ir.ExecutorConfig{
					Type: tt.executorType,
				},
			}
			err := validateContainer(result)

			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "does not support container field")
				assert.Contains(t, err.Error(), tt.executorType)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateSubDAG(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		executorType string
		subDAG       *ir.SubDAG
		wantErr      bool
	}{
		// Executors that support SubDAG
		{
			name:         "SubDAGWithDAGExecutor",
			executorType: "dag",
			subDAG:       &ir.SubDAG{Name: "child-dag"},
			wantErr:      false,
		},
		{
			name:         "SubDAGWithParallelExecutor",
			executorType: "parallel",
			subDAG:       &ir.SubDAG{Name: "child-dag"},
			wantErr:      false,
		},
		// Executors that do not support SubDAG
		{
			name:         "SubDAGWithCommandExecutor",
			executorType: "command",
			subDAG:       &ir.SubDAG{Name: "child-dag"},
			wantErr:      true,
		},
		{
			name:         "SubDAGWithSSHExecutor",
			executorType: "ssh",
			subDAG:       &ir.SubDAG{Name: "child-dag"},
			wantErr:      true,
		},
		{
			name:         "SubDAGWithDockerExecutor",
			executorType: "docker",
			subDAG:       &ir.SubDAG{Name: "child-dag"},
			wantErr:      true,
		},
		// Nil SubDAG - should always pass
		{
			name:         "NilSubDAGWithCommandExecutor",
			executorType: "command",
			subDAG:       nil,
			wantErr:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := &ir.Step{
				SubDAG: tt.subDAG,
				ExecutorConfig: ir.ExecutorConfig{
					Type: tt.executorType,
				},
			}
			err := validateSubDAG(result)

			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "does not support call field")
				assert.Contains(t, err.Error(), tt.executorType)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateCommand(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		executorType string
		commands     []ir.CommandEntry
		wantErr      bool
	}{
		// Executors that support command
		{
			name:         "CommandWithDefaultExecutor",
			executorType: "",
			commands:     []ir.CommandEntry{{Command: "echo", Args: []string{"hello"}}},
			wantErr:      false,
		},
		{
			name:         "CommandWithShellExecutor",
			executorType: "shell",
			commands:     []ir.CommandEntry{{Command: "echo", Args: []string{"hello"}}},
			wantErr:      false,
		},
		{
			name:         "CommandWithCommandExecutor",
			executorType: "command",
			commands:     []ir.CommandEntry{{Command: "echo", Args: []string{"hello"}}},
			wantErr:      false,
		},
		{
			name:         "CommandWithDockerExecutor",
			executorType: "docker",
			commands:     []ir.CommandEntry{{Command: "echo", Args: []string{"hello"}}},
			wantErr:      false,
		},
		{
			name:         "CommandWithSSHExecutor",
			executorType: "ssh",
			commands:     []ir.CommandEntry{{Command: "echo", Args: []string{"hello"}}},
			wantErr:      false,
		},
		{
			name:         "CommandWithJQExecutor",
			executorType: "jq",
			commands:     []ir.CommandEntry{{Command: ".foo"}},
			wantErr:      false,
		},
		{
			name:         "CommandWithHTTPExecutor",
			executorType: "http",
			commands:     []ir.CommandEntry{{Command: "GET", Args: []string{"https://example.com"}}},
			wantErr:      false,
		},
		{
			name:         "CommandWithArchiveExecutor",
			executorType: "archive",
			commands:     []ir.CommandEntry{{Command: "extract"}},
			wantErr:      false,
		},
		// Executors that do not support command
		{
			name:         "CommandWithDAGExecutor",
			executorType: "dag",
			commands:     []ir.CommandEntry{{Command: "echo", Args: []string{"hello"}}},
			wantErr:      true,
		},
		{
			name:         "CommandWithSubworkflowExecutor",
			executorType: "subworkflow",
			commands:     []ir.CommandEntry{{Command: "echo", Args: []string{"hello"}}},
			wantErr:      true,
		},
		{
			name:         "CommandWithParallelExecutor",
			executorType: "parallel",
			commands:     []ir.CommandEntry{{Command: "echo", Args: []string{"hello"}}},
			wantErr:      true,
		},
		{
			// The command carries the mail operation, such as search.
			name:         "CommandWithMailExecutor",
			executorType: "mail",
			commands:     []ir.CommandEntry{{Command: "search"}},
			wantErr:      false,
		},
		// Empty commands - should always pass
		{
			name:         "NoCommandsWithDAGExecutor",
			executorType: "dag",
			commands:     nil,
			wantErr:      false,
		},
		{
			name:         "EmptyCommandsWithMailExecutor",
			executorType: "mail",
			commands:     []ir.CommandEntry{},
			wantErr:      false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := &ir.Step{
				Commands: tt.commands,
				ExecutorConfig: ir.ExecutorConfig{
					Type: tt.executorType,
				},
			}
			err := validateCommand(result)

			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "does not support command field")
				assert.Contains(t, err.Error(), tt.executorType)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateWorkerSelector(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		executorType   string
		workerSelector map[string]string
		wantErr        bool
	}{
		// Executors that support worker_selector
		{
			name:           "WorkerSelectorWithDAGExecutor",
			executorType:   "dag",
			workerSelector: map[string]string{"env": "prod"},
			wantErr:        false,
		},
		{
			name:           "WorkerSelectorWithSubworkflowExecutor",
			executorType:   "subworkflow",
			workerSelector: map[string]string{"env": "prod"},
			wantErr:        false,
		},
		{
			name:           "WorkerSelectorWithParallelExecutor",
			executorType:   "parallel",
			workerSelector: map[string]string{"env": "prod"},
			wantErr:        false,
		},
		// Executors that do not support worker_selector
		{
			name:           "WorkerSelectorWithShellExecutor",
			executorType:   "shell",
			workerSelector: map[string]string{"env": "prod"},
			wantErr:        true,
		},
		{
			name:           "WorkerSelectorWithCommandExecutor",
			executorType:   "command",
			workerSelector: map[string]string{"env": "prod"},
			wantErr:        true,
		},
		{
			name:           "WorkerSelectorWithDockerExecutor",
			executorType:   "docker",
			workerSelector: map[string]string{"env": "prod"},
			wantErr:        true,
		},
		{
			name:           "WorkerSelectorWithMailExecutor",
			executorType:   "mail",
			workerSelector: map[string]string{"env": "prod"},
			wantErr:        true,
		},
		// Empty worker_selector - should always pass
		{
			name:           "NoWorkerSelectorWithShellExecutor",
			executorType:   "shell",
			workerSelector: nil,
			wantErr:        false,
		},
		{
			name:           "EmptyWorkerSelectorWithShellExecutor",
			executorType:   "shell",
			workerSelector: map[string]string{},
			wantErr:        false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := &ir.Step{
				WorkerSelector: tt.workerSelector,
				ExecutorConfig: ir.ExecutorConfig{
					Type: tt.executorType,
				},
			}
			err := validateWorkerSelector(result)

			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "does not support worker_selector field")
				assert.Contains(t, err.Error(), tt.executorType)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestStepValidationMessagesUseYAMLTerms(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  func() error
		want string
	}{
		{
			name: "unsupported command",
			err: func() error {
				return validateCommand(&ir.Step{
					Commands:       []ir.CommandEntry{{Command: "echo", Args: []string{"hello"}}},
					ExecutorConfig: ir.ExecutorConfig{Type: "dag"},
				})
			},
			want: `action "dag" does not support command field`,
		},
		{
			name: "unsupported multiple commands",
			err: func() error {
				return validateMultipleCommands(&ir.Step{
					Commands: []ir.CommandEntry{
						{Command: "GET", Args: []string{"https://example.com"}},
						{Command: "POST", Args: []string{"https://example.com"}},
					},
					ExecutorConfig: ir.ExecutorConfig{Type: "http"},
				})
			},
			want: `action "http" supports only one command`,
		},
		{
			name: "unsupported llm",
			err: func() error {
				return validateLLM(&ir.Step{
					ExecutorConfig: ir.ExecutorConfig{Type: "shell"},
					LLM:            &ir.LLMConfig{Provider: "openai", Model: "gpt-4"},
				})
			},
			want: `action "shell" does not support llm field`,
		},
		{
			name: "unknown type",
			err: func() error {
				result := &ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: make(map[string]any)}}
				return buildStepExecutor(testStepBuildContext(), &step{Type: "non-existent"}, result)
			},
			want: `unknown action "non-existent"`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := tt.err()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			assert.NotContains(t, err.Error(), "executor")
			assert.NotContains(t, err.Error(), "executor_config")
		})
	}
}

func TestUnregisteredExecutorValidation(t *testing.T) {
	t.Parallel()

	yaml := `
steps:
  - name: invalid-step
    action: non-existent
`
	tmpDir := t.TempDir()
	tmpFile := filepath.Join(tmpDir, "test.yaml")
	err := os.WriteFile(tmpFile, []byte(yaml), 0644)
	assert.NoError(t, err)

	_, err = Load(context.Background(), tmpFile)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "unknown action \"non-existent\"")
	assert.NotContains(t, err.Error(), "does not support command field")
	assert.NotContains(t, err.Error(), "executor")
}

func TestBuildStepLogOutput(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		yaml        string
		expected    ir.LogOutputMode
		wantErr     bool
		errContains string
	}{
		{
			name:     "Default_InheritFromDAG",
			yaml:     "",
			expected: "", // Empty means inherit from DAG
		},
		{
			name:     "ExplicitSeparate",
			yaml:     "log_output: separate",
			expected: ir.LogOutputSeparate,
		},
		{
			name:     "Merged",
			yaml:     "log_output: merged",
			expected: ir.LogOutputMerged,
		},
		{
			name:     "MergedUppercase",
			yaml:     "log_output: MERGED",
			expected: ir.LogOutputMerged,
		},
		{
			name:        "InvalidValue",
			yaml:        "log_output: invalid",
			wantErr:     true,
			errContains: "invalid log_output value",
		},
		{
			name:        "InvalidValue_Both",
			yaml:        "log_output: both",
			wantErr:     true,
			errContains: "invalid log_output value",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var s step
			if tt.yaml != "" {
				err := yaml.Unmarshal([]byte(tt.yaml), &s)
				if tt.wantErr {
					require.Error(t, err)
					assert.Contains(t, err.Error(), tt.errContains)
					return
				}
				require.NoError(t, err)
			}

			result, err := buildStepLogOutput(testStepBuildContext(), &s)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestValidateStdoutStderr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		stdout         string
		stderr         string
		stdoutArtifact string
		stderrArtifact string
		wantErr        bool
		errContains    string
	}{
		{
			name:    "BothEmpty_Valid",
			stdout:  "",
			stderr:  "",
			wantErr: false,
		},
		{
			name:    "OnlyStdout_Valid",
			stdout:  "/tmp/output.log",
			stderr:  "",
			wantErr: false,
		},
		{
			name:    "OnlyStderr_Valid",
			stdout:  "",
			stderr:  "/tmp/error.log",
			wantErr: false,
		},
		{
			name:    "DifferentFiles_Valid",
			stdout:  "/tmp/output.log",
			stderr:  "/tmp/error.log",
			wantErr: false,
		},
		{
			name:        "SameFile_Error",
			stdout:      "/tmp/combined.log",
			stderr:      "/tmp/combined.log",
			wantErr:     true,
			errContains: "stdout and stderr cannot point to the same file",
		},
		{
			name:        "SameFile_Error_ContainsFilename",
			stdout:      "/var/log/app.log",
			stderr:      "/var/log/app.log",
			wantErr:     true,
			errContains: "/var/log/app.log",
		},
		{
			name:        "SameFile_Error_SuggestsMerged",
			stdout:      "output.log",
			stderr:      "output.log",
			wantErr:     true,
			errContains: "log_output: merged",
		},
		{
			name:           "SameArtifact_Error",
			stdoutArtifact: "reports/combined.log",
			stderrArtifact: "reports/combined.log",
			wantErr:        true,
			errContains:    "stdout.artifact and stderr.artifact cannot point to the same file",
		},
		{
			name:           "DifferentArtifacts_Valid",
			stdoutArtifact: "reports/stdout.log",
			stderrArtifact: "reports/stderr.log",
			wantErr:        false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			step := &ir.Step{
				Stdout:         tt.stdout,
				Stderr:         tt.stderr,
				StdoutArtifact: tt.stdoutArtifact,
				StderrArtifact: tt.stderrArtifact,
			}

			err := validateStdoutStderr(step)

			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errContains)
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestBuildStep_StdoutStderrSameFile_Error(t *testing.T) {
	t.Parallel()

	data := []byte(`
name: test-step
run: echo hello
stdout: /tmp/combined.log
stderr: /tmp/combined.log
`)

	var s step
	err := yaml.Unmarshal(data, &s)
	require.NoError(t, err)

	_, err = s.build(testStepBuildContext())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stdout and stderr cannot point to the same file")
	assert.Contains(t, err.Error(), "log_output: merged")
}

func TestBuildStep_StdoutStderrSameArtifact_Error(t *testing.T) {
	t.Parallel()

	data := []byte(`
name: test-step
run: echo hello
stdout:
  artifact: reports/combined.log
stderr:
  artifact: reports/combined.log
`)

	var s step
	err := yaml.Unmarshal(data, &s)
	require.NoError(t, err)

	_, err = s.build(testStepBuildContext())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stdout.artifact and stderr.artifact cannot point to the same file")
	assert.Contains(t, err.Error(), "log_output: merged")
}

func TestBuildStepExecutorNewFormat(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		step     *step
		ctx      stepBuildContext
		expected ir.ExecutorConfig
		wantErr  bool
	}{
		{
			name: "NewFormat_TypeOnly",
			step: &step{Type: "http"},
			ctx:  testStepBuildContext(),
			expected: ir.ExecutorConfig{
				Type:   "http",
				Config: make(map[string]any),
			},
		},
		{
			name: "NewFormat_TypeAndConfig",
			step: &step{
				Type: "ssh",
				Config: map[string]any{
					"host": "server.com",
					"user": "ubuntu",
				},
			},
			ctx: testStepBuildContext(),
			expected: ir.ExecutorConfig{
				Type: "ssh",
				Config: map[string]any{
					"host": "server.com",
					"user": "ubuntu",
				},
			},
		},
		{
			name: "NewFormat_ConfigOnly",
			step: &step{
				Config: map[string]any{
					"timeout": 30,
				},
			},
			ctx: testStepBuildContext(),
			expected: ir.ExecutorConfig{
				Type: "",
				Config: map[string]any{
					"timeout": 30,
				},
			},
		},
		{
			name: "NewFormat_TakesPrecedenceOverContainerInference",
			step: &step{
				Type: "http",
			},
			ctx: stepBuildContext{
				buildContext: testBuildContext(),
				dag:          &ir.DAG{Container: &ir.Container{Image: "alpine"}},
			},
			expected: ir.ExecutorConfig{
				Type:   "http",
				Config: make(map[string]any),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := &ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: make(map[string]any)}}
			err := buildStepExecutor(tt.ctx, tt.step, result)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.expected.Type, result.ExecutorConfig.Type)
			assert.Equal(t, tt.expected.Config, result.ExecutorConfig.Config)
		})
	}
}

func TestStepExecutorNewFormat_Integration(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		yaml        string
		wantType    string
		wantConfig  map[string]any
		wantErr     bool
		errContains string
	}{
		{
			name: "NewFormat_SSH",
			yaml: `steps:
  - name: deploy
    action: ssh.run
    with:
      command: uptime
      host: prod.example.com
      user: deploy
      port: 22
`,
			wantType: "ssh",
			wantConfig: map[string]any{
				"host": "prod.example.com",
				"user": "deploy",
				"port": uint64(22),
			},
		},
		{
			name: "NewFormat_HTTP",
			yaml: `steps:
  - name: webhook
    action: http.request
    with:
      method: POST
      url: https://api.example.com
      timeout: 30
      headers:
        Authorization: Bearer token123
`,
			wantType: "http",
			wantConfig: map[string]any{
				"method":  "POST",
				"url":     "https://api.example.com",
				"timeout": uint64(30),
				"headers": map[string]any{
					"Authorization": "Bearer token123",
				},
			},
		},
		{
			name: "NewFormat_JQ",
			yaml: `steps:
  - name: parse
    action: jq.filter
    with:
      filter: .name
      raw: true
`,
			wantType: "jq",
			wantConfig: map[string]any{
				"raw": true,
			},
		},
		{
			name: "NewFormat_SSH",
			yaml: `steps:
  - name: ssh-step
    action: ssh.run
    with:
      command: uptime
      host: example.com
`,
			wantType: "ssh",
			wantConfig: map[string]any{
				"host": "example.com",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tmpDir := t.TempDir()
			tmpFile := filepath.Join(tmpDir, "test.yaml")
			err := os.WriteFile(tmpFile, []byte(tt.yaml), 0644)
			require.NoError(t, err)

			dag, err := Load(context.Background(), tmpFile)

			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errContains)
				return
			}

			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)

			step := dag.Steps[0]
			assert.Equal(t, tt.wantType, step.ExecutorConfig.Type)
			for k, v := range tt.wantConfig {
				assert.Equal(t, v, step.ExecutorConfig.Config[k], "config key %q mismatch", k)
			}
		})
	}
}

func TestValidateLLM(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		step    *ir.Step
		wantErr bool
		errMsg  string
	}{
		{
			name:    "NilLLM",
			step:    &ir.Step{},
			wantErr: false,
		},
		{
			name: "ValidChatStep",
			step: &ir.Step{
				ExecutorConfig: ir.ExecutorConfig{Type: "chat"},
				LLM:            &ir.LLMConfig{Provider: "openai", Model: "gpt-4"},
				Messages:       []ir.PromptMessage{{Role: "user", Content: "hello"}},
			},
			wantErr: false,
		},
		{
			name: "UnsupportedExecutorType",
			step: &ir.Step{
				ExecutorConfig: ir.ExecutorConfig{Type: "shell"},
				LLM:            &ir.LLMConfig{Provider: "openai", Model: "gpt-4"},
			},
			wantErr: true,
			errMsg:  "does not support llm field",
		},
		{
			name: "MissingProvider",
			step: &ir.Step{
				ExecutorConfig: ir.ExecutorConfig{Type: "chat"},
				LLM:            &ir.LLMConfig{Model: "gpt-4"},
				Messages:       []ir.PromptMessage{{Role: "user", Content: "hello"}},
			},
			wantErr: true,
			errMsg:  "provider is required",
		},
		{
			name: "MissingModel",
			step: &ir.Step{
				ExecutorConfig: ir.ExecutorConfig{Type: "chat"},
				LLM:            &ir.LLMConfig{Provider: "openai"},
				Messages:       []ir.PromptMessage{{Role: "user", Content: "hello"}},
			},
			wantErr: true,
			errMsg:  "model is required",
		},
		{
			name: "MissingMessages",
			step: &ir.Step{
				ExecutorConfig: ir.ExecutorConfig{Type: "chat"},
				LLM:            &ir.LLMConfig{Provider: "openai", Model: "gpt-4"},
			},
			wantErr: true,
			errMsg:  "at least one message is required",
		},
		{
			name: "NoMessagesForExecutorWithoutMessages",
			step: &ir.Step{
				ExecutorConfig: ir.ExecutorConfig{Type: "llm_tool"},
				LLM:            &ir.LLMConfig{Provider: "openai", Model: "gpt-4"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateLLM(tt.step)
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateMessages(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		step    *ir.Step
		wantErr bool
	}{
		{
			name:    "NoMessages",
			step:    &ir.Step{},
			wantErr: false,
		},
		{
			name: "MessagesWithChatExecutor",
			step: &ir.Step{
				ExecutorConfig: ir.ExecutorConfig{Type: "chat"},
				Messages:       []ir.PromptMessage{{Role: "user", Content: "hello"}},
			},
			wantErr: false,
		},
		{
			name: "MessagesWithUnsupportedExecutor",
			step: &ir.Step{
				ExecutorConfig: ir.ExecutorConfig{Type: "shell"},
				Messages:       []ir.PromptMessage{{Role: "user", Content: "hello"}},
			},
			wantErr: true,
		},
		{
			name: "MessagesWithLLMExecutorWithoutMessages",
			step: &ir.Step{
				ExecutorConfig: ir.ExecutorConfig{Type: "llm_tool"},
				Messages:       []ir.PromptMessage{{Role: "user", Content: "hello"}},
			},
			wantErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := validateMessages(tt.step)
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "does not support messages field")
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestBuildStepLLM(t *testing.T) {
	t.Parallel()

	temp := func(v float64) *float64 { return &v }
	tokens := func(v int) *int { return &v }
	model := func(s string) types.ModelValue {
		var m types.ModelValue
		_ = yaml.Unmarshal([]byte(s), &m)
		return m
	}

	tests := []struct {
		name    string
		step    *step
		dag     *ir.DAG
		wantErr bool
		errMsg  string
	}{
		{
			name:    "NonLLMExecutor",
			step:    &step{},
			wantErr: false,
		},
		{
			name: "InheritFromDAG",
			step: &step{Type: "chat"},
			dag: &ir.DAG{
				LLM: &ir.LLMConfig{Provider: "openai", Model: "gpt-4"},
			},
			wantErr: false,
		},
		{
			name: "InvalidProvider",
			step: &step{
				Type: "chat",
				LLM:  &llmConfig{Provider: "invalid", Model: model("test")},
			},
			wantErr: true,
			errMsg:  "llm.provider",
		},
		{
			name: "MissingModel",
			step: &step{
				Type: "chat",
				LLM:  &llmConfig{Provider: "openai"},
			},
			wantErr: true,
			errMsg:  "llm.model",
		},
		{
			name: "TemperatureTooLow",
			step: &step{
				Type: "chat",
				LLM:  &llmConfig{Provider: "openai", Model: model("gpt-4"), Temperature: temp(-0.1)},
			},
			wantErr: true,
			errMsg:  "llm.temperature",
		},
		{
			name: "TemperatureTooHigh",
			step: &step{
				Type: "chat",
				LLM:  &llmConfig{Provider: "openai", Model: model("gpt-4"), Temperature: temp(2.1)},
			},
			wantErr: true,
			errMsg:  "llm.temperature",
		},
		{
			name: "MaxTokensInvalid",
			step: &step{
				Type: "chat",
				LLM:  &llmConfig{Provider: "openai", Model: model("gpt-4"), MaxTokens: tokens(0)},
			},
			wantErr: true,
			errMsg:  "llm.max_tokens",
		},
		{
			name: "TopPTooLow",
			step: &step{
				Type: "chat",
				LLM:  &llmConfig{Provider: "openai", Model: model("gpt-4"), TopP: temp(-0.1)},
			},
			wantErr: true,
			errMsg:  "llm.top_p",
		},
		{
			name: "TopPTooHigh",
			step: &step{
				Type: "chat",
				LLM:  &llmConfig{Provider: "openai", Model: model("gpt-4"), TopP: temp(1.1)},
			},
			wantErr: true,
			errMsg:  "llm.top_p",
		},
		{
			name: "ValidConfig",
			step: &step{
				Type: "chat",
				LLM: &llmConfig{
					Provider:    "openai",
					Model:       model("gpt-4"),
					Temperature: temp(0.7),
					MaxTokens:   tokens(100),
					TopP:        temp(0.9),
				},
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := &ir.Step{ExecutorConfig: ir.ExecutorConfig{Config: make(map[string]any)}}

			// Build executor first to set the type
			ctx := stepBuildContext{
				buildContext: buildContext{ctx: context.Background()},
				dag:          tt.dag,
			}
			_ = buildStepExecutor(ctx, tt.step, result)

			err := buildStepLLM(ctx, tt.step, result)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestBuildThinkingConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		cfg     *thinkingConfig
		wantErr bool
		errMsg  string
	}{
		{
			name:    "NilConfig",
			cfg:     nil,
			wantErr: false,
		},
		{
			name:    "ValidLowEffort",
			cfg:     &thinkingConfig{Enabled: true, Effort: "low"},
			wantErr: false,
		},
		{
			name:    "ValidMediumEffort",
			cfg:     &thinkingConfig{Enabled: true, Effort: "medium"},
			wantErr: false,
		},
		{
			name:    "ValidHighEffort",
			cfg:     &thinkingConfig{Enabled: true, Effort: "high"},
			wantErr: false,
		},
		{
			name:    "ValidNoneEffort",
			cfg:     &thinkingConfig{Enabled: true, Effort: "none"},
			wantErr: false,
		},
		{
			name:    "ValidMaxEffort",
			cfg:     &thinkingConfig{Enabled: true, Effort: "max"},
			wantErr: false,
		},
		{
			name:    "InvalidEffort",
			cfg:     &thinkingConfig{Enabled: true, Effort: "invalid"},
			wantErr: true,
			errMsg:  "thinking.effort",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result, err := buildThinkingConfig(tt.cfg)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				require.NoError(t, err)
				if tt.cfg == nil {
					assert.Nil(t, result)
				} else {
					assert.NotNil(t, result)
					assert.Equal(t, tt.cfg.Enabled, result.Enabled)
				}
			}
		})
	}
}

func TestBuildStepMessages(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		step    *step
		wantErr bool
		errMsg  string
		wantLen int
	}{
		{
			name:    "NoMessages",
			step:    &step{},
			wantErr: false,
			wantLen: 0,
		},
		{
			name: "ValidMessages",
			step: &step{
				Messages: []llmMessage{
					{Role: "user", Content: "hello"},
					{Role: "assistant", Content: "hi"},
				},
			},
			wantErr: false,
			wantLen: 2,
		},
		{
			name: "MissingRole",
			step: &step{
				Messages: []llmMessage{{Content: "hello"}},
			},
			wantErr: true,
			errMsg:  "messages[0].role",
		},
		{
			name: "InvalidRole",
			step: &step{
				Messages: []llmMessage{{Role: "invalid", Content: "hello"}},
			},
			wantErr: true,
			errMsg:  "messages[0].role",
		},
		{
			name: "MissingContent",
			step: &step{
				Messages: []llmMessage{{Role: "user"}},
			},
			wantErr: true,
			errMsg:  "messages[0].content",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			result := &ir.Step{}
			err := buildStepMessages(tt.step, result)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.errMsg)
			} else {
				require.NoError(t, err)
				assert.Len(t, result.Messages, tt.wantLen)
			}
		})
	}
}

func TestLoadBuildStepPaths(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
type: build
working_dir: .
steps:
  - id: build
    name: build
    run: echo build
    inputs:
      - name: source
        path: source.txt
    outputs:
      - name: artifact
        path: artifact.txt
`), WithoutEval())
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)
	assert.Equal(t, ir.TypeBuild, dag.Type)
	assert.Equal(t, []ir.StepInputDeclaration{{Name: "source", Path: "source.txt"}}, dag.Steps[0].Inputs)
	assert.Equal(t, []ir.StepOutputDeclaration{{Name: "artifact", Path: "artifact.txt"}}, dag.Steps[0].Outputs)
}

func TestLoadBuildStepPathValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		yaml       string
		wantDetail string
	}{
		{
			name: "path declarations require build workflow",
			yaml: `
steps:
  - id: build
    name: build
    run: echo build
    outputs:
      - name: artifact
        path: artifact.txt
`,
			wantDetail: "declares build paths",
		},
		{
			name: "path and value type are mutually exclusive",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    name: build
    run: echo build
    outputs:
      - name: artifact
        type: string
        path: artifact.txt
`,
			wantDetail: "type and path",
		},
		{
			name: "relative paths require stable base",
			yaml: `
type: build
steps:
  - id: build
    name: build
    run: echo build
    inputs:
      - name: source
        path: source.txt
`,
			wantDetail: "relative build paths",
		},
		{
			name: "handler paths are unsupported",
			yaml: `
type: build
working_dir: .
handler_on:
  success:
    id: cleanup
    run: echo cleanup
    inputs:
      - name: source
        path: source.txt
steps:
  - name: build
    run: echo build
`,
			wantDetail: "not supported in lifecycle handlers",
		},
		{
			name: "foreach body paths are unsupported",
			yaml: `
type: build
working_dir: .
steps:
  - name: batches
    foreach:
      items: [one]
      steps:
        - id: build
          run: echo build
          outputs:
            - name: first
              path: first.txt
            - name: second
              path: second.txt
`,
			wantDetail: "not supported in foreach steps",
		},
		{
			name: "missing input name reports required field",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    run: echo build
    inputs:
      - path: source.txt
`,
			wantDetail: "name is required",
		},
		{
			name: "missing input path reports required field",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    run: echo build
    inputs:
      - name: source
`,
			wantDetail: "path is required",
		},
		{
			name: "step output references are too late for paths",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    name: build
    run: echo build
    inputs:
      - name: source
        path: ${steps.fetch.outputs.path}
`,
			wantDetail: "must resolve before step execution",
		},
		{
			name: "command substitution is unavailable to paths",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    name: build
    run: echo build
    inputs:
      - name: source
        path: $(find-source)
`,
			wantDetail: "cannot use command substitution",
		},
		{
			name: "input references are unavailable to paths",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    name: build
    run: echo build
    inputs:
      - name: source
        path: ${inputs.source}
`,
			wantDetail: "must resolve before step execution",
		},
		{
			name: "input references are unavailable to setup fields",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    name: build
    run: echo build
    working_dir: ${inputs.source}
    inputs:
      - name: source
        path: source.txt
`,
			wantDetail: "unavailable before step execution",
		},
		{
			name: "input references are unavailable to output redirection",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    name: build
    run: echo build
    stdout: ${inputs.source}
    inputs:
      - name: source
        path: source.txt
`,
			wantDetail: "unavailable before step execution",
		},
		{
			name: "input references are unavailable to shell configuration",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    name: build
    command: echo build
    shell: [sh, "${inputs.source}"]
    inputs:
      - name: source
        path: source.txt
`,
			wantDetail: "unavailable before step execution",
		},
		{
			name: "path output cannot mark failed attempt successful",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    name: build
    run: echo build
    continue_on:
      failure: true
      mark_success: true
    outputs:
      - name: artifact
        path: artifact.txt
`,
			wantDetail: "continue_on.mark_success",
		},
		{
			name: "attempt output references are unavailable to preconditions",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    name: build
    run: echo build
    outputs:
      - name: artifact
        path: artifact.txt
    preconditions:
      - condition: test -f ${outputs.artifact}
`,
			wantDetail: "available only during executor attempts",
		},
		{
			name: "attempt output references are unavailable to retry policy",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    name: build
    run: echo build
    outputs:
      - name: artifact
        path: artifact.txt
    retry_policy:
      limit: ${outputs.artifact}
      interval_sec: 1
`,
			wantDetail: "available only during executor attempts",
		},
		{
			name: "attempt output references are unavailable to repeat policy",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    name: build
    run: echo build
    outputs:
      - name: artifact
        path: artifact.txt
    repeat_policy:
      repeat: while
      condition: test -f ${outputs.artifact}
`,
			wantDetail: "available only during executor attempts",
		},
		{
			name: "attempt output references are unavailable to output redirection",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    name: build
    run: echo build
    stdout: ${outputs.artifact}
    outputs:
      - name: artifact
        path: artifact.txt
`,
			wantDetail: "available only during executor attempts",
		},
		{
			name: "attempt output references are unavailable to shell configuration",
			yaml: `
type: build
working_dir: .
steps:
  - id: build
    name: build
    command: echo build
    shell: [sh, "${outputs.artifact}"]
    outputs:
      - name: artifact
        path: artifact.txt
`,
			wantDetail: "available only during executor attempts",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := LoadYAML(context.Background(), []byte(tt.yaml), WithoutEval())
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantDetail)
		})
	}
}

func TestLoadBuildStepRuntimeOutputReferences(t *testing.T) {
	t.Parallel()

	for _, reference := range []string{
		"${build.stdout}",
		"${build.stderr}",
		"${build.exit_code}",
		"${build.output}",
		"${build.outputs.result}",
	} {
		t.Run(reference, func(t *testing.T) {
			t.Parallel()
			_, err := LoadYAML(context.Background(), []byte(`
type: build
working_dir: .
steps:
  - id: build
    run: echo build
    outputs:
      - name: artifact
        path: artifact.txt
  - id: consume
    depends: [build]
    run: echo "`+reference+`"
`), WithoutEval())
			require.Error(t, err)
			assert.Contains(t, err.Error(), "runtime outputs from reusable build step build are unavailable on reuse")
		})
	}
}

func TestLoadBuildStepAllowsStableOutputReferences(t *testing.T) {
	t.Parallel()

	_, err := LoadYAML(context.Background(), []byte(`
type: build
working_dir: .
steps:
  - id: build
    run: echo build
    outputs:
      - name: artifact
        path: artifact.txt
  - id: consume
    depends: [build]
    run: cat ${steps.build.outputs.artifact}
`), WithoutEval())
	require.NoError(t, err)

	_, err = LoadYAML(context.Background(), []byte(`
type: build
working_dir: .
steps:
  - id: build
    run: echo build
    output: RESULT
    outputs:
      - name: artifact
        path: artifact.txt
  - id: consume
    depends: [build]
    run: cat ${build.stdout}
`), WithoutEval())
	require.NoError(t, err)
}

// The artifact-relative path rule is implemented twice: here for authored
// values, and as cleanArtifactOutputPath in internal/runtime for values
// resolved at run time. Human-task artifact safety depends on the two
// agreeing, so this table is kept byte-identical with
// TestCleanArtifactOutputPathAgreement apart from the empty-path message,
// which is the one intended divergence.
func TestCleanStepArtifactPathAgreement(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		input   string
		want    string
		wantErr string
	}{
		{name: "Empty", input: "", wantErr: "path must not be empty"},
		{name: "WhitespaceOnly", input: "   ", wantErr: "path must not be empty"},
		{name: "Absolute", input: "/etc/passwd", wantErr: "artifact path must be relative"},
		{name: "Home", input: "~", wantErr: "artifact path must be relative"},
		{name: "HomeRelative", input: "~/secret", wantErr: "artifact path must be relative"},
		{name: "WindowsDrive", input: "C:/secret", wantErr: "artifact path must be relative"},
		{name: "LeadingParent", input: "../secret", wantErr: "artifact path must not contain parent directory segments"},
		{name: "InteriorParent", input: "a/../b", wantErr: "artifact path must not contain parent directory segments"},
		{name: "CurrentDirectory", input: ".", wantErr: "artifact path must name a file"},
		{name: "Backslashes", input: `reports\test.html`, want: "reports/test.html"},
		{name: "TrailingSlash", input: "reports/", want: "reports"},
		{name: "DoubleSeparator", input: "a//b.txt", want: "a/b.txt"},
		{name: "LeadingDotSlash", input: "./a.txt", want: "a.txt"},
		{name: "SurroundingSpace", input: "  a.txt  ", want: "a.txt"},
		{name: "Nested", input: "reports/2026/a.txt", want: "reports/2026/a.txt"},
		{name: "UnresolvedReference", input: "${params.OUT}/report.html", want: "${params.OUT}/report.html"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := cleanStepArtifactPath(tt.input)

			if tt.wantErr != "" {
				require.EqualError(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

// The DAG JSON schema re-encodes the artifact-path rule as a regular
// expression so the editor can flag a bad path before the parser sees it.
// That makes it a second implementation of cleanStepArtifactPath, in another
// language, and it is only useful while the two agree.
func TestArtifactPathSchemaPatternMatchesParser(t *testing.T) {
	t.Parallel()

	var doc struct {
		Definitions map[string]struct {
			Properties map[string]struct {
				Items *struct {
					Not *struct {
						Pattern string `json:"pattern"`
					} `json:"not"`
				} `json:"items"`
			} `json:"properties"`
		} `json:"definitions"`
	}
	require.NoError(t, json.Unmarshal(cmnschema.DAGSchemaJSON, &doc))

	items := doc.Definitions["humanTaskActionConfig"].Properties["artifacts"].Items
	require.NotNil(t, items)
	require.NotNil(t, items.Not, "artifacts.items must keep its rejection pattern")
	reject := regexp.MustCompile(items.Not.Pattern)

	for _, input := range []string{
		"", "   ", "/etc/passwd", "~", "~/secret", "C:/secret", `\secret`,
		"../secret", "a/../b", "a/..", "..", ".", "  ~  ",
		`reports\test.html`, "reports/", "a//b.txt", "./a.txt", "  a.txt  ",
		"reports/2026/a.txt", "${params.OUT}/report.html", "~foo", "a/..b/c",
		"...", "a.txt",
	} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()

			_, err := cleanStepArtifactPath(input)
			// minLength and the \S pattern already reject these two.
			schemaRejects := reject.MatchString(input) ||
				input == "" || strings.TrimSpace(input) == ""

			assert.Equal(t, err != nil, schemaRejects,
				"schema and parser disagree on %q", input)
		})
	}
}

// An llm block given on its own reads and is checked as a step's llm field
// is.
func TestParseLLMConfig(t *testing.T) {
	t.Parallel()

	cfg, err := ParseLLMConfig([]byte("provider: openrouter\nmodel: deepseek/deepseek-v4-flash\napi_key_name: OPENROUTER_API_KEY\n"))
	require.NoError(t, err)
	assert.Equal(t, &ir.LLMConfig{Provider: "openrouter", Model: "deepseek/deepseek-v4-flash", APIKeyName: "OPENROUTER_API_KEY"}, cfg)

	cfg, err = ParseLLMConfig([]byte(`{"model": [{"provider": "openai", "name": "gpt-5-mini"}, {"provider": "local", "name": "qwen3", "base_url": "http://127.0.0.1:11434/v1"}]}`))
	require.NoError(t, err)
	require.Len(t, cfg.Models, 2)
	assert.Equal(t, "http://127.0.0.1:11434/v1", cfg.Models[1].BaseURL)

	for input, want := range map[string]string{
		"provider: someai\nmodel: m\n":               "llm.provider",
		"provider: openai\n":                         "model must be specified",
		"provider: openai\nmodel_name: gpt-5-mini\n": "model_name",
		"provider: openai\nmodel: m\ntemperature: 3": "temperature must be between 0.0 and 2.0",
	} {
		_, err := ParseLLMConfig([]byte(input))
		assert.ErrorContains(t, err, want, input)
	}
}
