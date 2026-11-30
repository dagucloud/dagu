// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmd"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateCommand(t *testing.T) {
	th := test.SetupCommand(t)

	t.Run("ValidSpec", func(t *testing.T) {
		dag := th.DAG(t, `
steps:
  - run: echo ok
`)

		th.RunCommand(t, cmd.Validate(), test.CmdTest{
			Args: []string{"validate", dag.Location},
		})
	})

	t.Run("HarnessWorkingDirWarning", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "harness_warning.yaml", `steps:
  - id: review
    action: harness.run
    with:
      provider: claude
      prompt: Review this repository.
`)
		assertContainsAll(t, validStderr(t, th, dagFile), dagFile+": warning: ", "working_dir", "review")
	})

	t.Run("StateExpectedVersionExpression", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "state_expected_version.yaml", `
steps:
  - id: load
    action: state.get
    output: STATE
    with:
      key: counters/jobs
      required: true
  - id: save
    action: state.set
    with:
      key: counters/jobs
      expected_version: "${steps.load.outputs.version}"
      value:
        count: 1
    depends: load
`)

		th.RunCommand(t, cmd.Validate(), test.CmdTest{
			Args: []string{"validate", dagFile},
		})
	})

	t.Run("BaseConfigStepTypes", func(t *testing.T) {
		require.NoError(t, os.WriteFile(th.Config.Paths.BaseConfig, []byte(`
step_types:
  greet:
    type: command
    input_schema:
      type: object
      additionalProperties: false
      required: [message]
      properties:
        message:
          type: string
    template:
      exec:
        command: /bin/echo
        args:
          - {$input: message}
`), 0600))

		dagFile := th.CreateDAGFile(t, "base_config_step_type.yaml", `
steps:
  - type: greet
    with:
      message: hello
`)

		th.RunCommand(t, cmd.Validate(), test.CmdTest{
			Args: []string{"validate", dagFile},
		})
	})

	t.Run("LegacySyntaxWarnsButSucceeds", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "legacy_syntax.yaml", `
steps:
  - command: echo legacy
`)

		assertContainsAll(t, validStderr(t, th, dagFile), dagFile+": warning: ", "deprecated", "steps[0].command", "use run")
	})

	t.Run("ValueReferenceNotices", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "value_resolution_notice.yaml", `
consts:
  - image: ${consts.missing}
steps:
  - run: echo ok
`)

		assertContainsAll(t, validStderr(t, th, dagFile), "${consts.missing}", "was left unchanged", "consts.image")
	})

	t.Run("RuntimeOnlyNoticesAreHiddenByDefault", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "runtime_only_notice.yaml", `
steps:
  - id: archive
    run: cp report.csv "${context.paths.artifacts_dir}/"
`)

		assert.Empty(t, validStderr(t, th, dagFile))
	})

	t.Run("RuntimeOnlyNoticesAreShownOnRequest", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "runtime_only_notice_shown.yaml", `
steps:
  - id: archive
    run: cp report.csv "${context.paths.artifacts_dir}/"
`)

		assertContainsAll(t, validStderr(t, th, "--show-unresolved", dagFile),
			dagFile+": ${context.paths.artifacts_dir}", "(reason: namespace_unavailable)")
	})

	t.Run("UnknownContextFieldIsReported", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "unknown_context_field.yaml", `
steps:
  - id: archive
    run: cp report.csv "${context.paths.artifact_dir}/"
`)

		assertContainsAll(t, validStderr(t, th, dagFile),
			dagFile+": warning: ${context.paths.artifact_dir}", "(reason: unknown_context_field)")
	})

	t.Run("ForeachReferenceOutsideItemScopeIsReported", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "foreach_reference_outside_item_scope.yaml", `
steps:
  - run: echo ${foreach.item}
`)

		assertContainsAll(t, validStderr(t, th, dagFile), "${foreach.item}", "(reason: namespace_unavailable)")
	})

	t.Run("StepEnvIsInScopeForOtherStepFields", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "step_env_scope.yaml", `
steps:
  - id: call
    env:
      - MY_ENDPOINT: https://example.internal/api
    action: http.request
    with:
      method: GET
      url: ${env.MY_ENDPOINT}
`)

		assert.NotContains(t, validStderr(t, th, "--show-unresolved", dagFile), "MY_ENDPOINT")
	})

	t.Run("StepOutputReferenceInfersDependency", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "step_output_inferred_dependency.yaml", `
steps:
  - id: build
    run: printf 'image=v1\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image
  - id: deploy
    run: echo ${steps.build.outputs.image}
`)

		assert.Equal(t, dagFile+": inferred build -> deploy (steps[1].run)\n", validStderr(t, th, dagFile))
	})

	t.Run("StepOutputReferenceCycle", func(t *testing.T) {
		th.LoggingOutput.Reset()
		dagFile := th.CreateDAGFile(t, "step_output_reference_cycle.yaml", `
steps:
  - id: a
    run: echo ${steps.b.outputs.y}
    outputs:
      - name: x
  - id: b
    run: echo ${steps.a.outputs.x}
    outputs:
      - name: y
`)

		err := th.RunCommandWithError(t, cmd.Validate(), test.CmdTest{
			Args: []string{"validate", dagFile},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "inferred dependency a -> b creates a cycle")
	})

	t.Run("V2SyntaxDoesNotWarn", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "v2_syntax.yaml", `
steps:
  - run: echo ok
`)

		assert.Empty(t, validStderr(t, th, dagFile))
	})

	t.Run("MixedRunAndLegacyFails", func(t *testing.T) {
		th.LoggingOutput.Reset()
		dagFile := th.CreateDAGFile(t, "mixed_v2_legacy.yaml", `
steps:
  - run: echo ok
    command: echo legacy
`)

		err := th.RunCommandWithError(t, cmd.Validate(), test.CmdTest{
			Args: []string{"validate", dagFile},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "run cannot be used together with command")
	})

	t.Run("InvalidDependency", func(t *testing.T) {
		// This DAG has a step depending on a non-existent step
		dagFile := th.CreateDAGFile(t, "invalid.yaml", `
type: graph
steps:
  - run: echo A
  - name: "b"
    run: echo B
    depends: ["missing_step"]
`)

		err := th.RunCommandWithError(t, cmd.Validate(), test.CmdTest{
			Args: []string{"validate", dagFile},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "Validation failed")
	})

	t.Run("EmptyDocumentBetweenDocumentsFails", func(t *testing.T) {
		// spec002 rejects an empty document wherever it appears, even when
		// every other document is valid.
		dagFile := th.CreateDAGFile(t, "empty_doc_between.yaml", `
steps:
  - run: echo ok
---
---
name: child
steps:
  - run: echo child
`)

		err := th.RunCommandWithError(t, cmd.Validate(), test.CmdTest{
			Args: []string{"validate", dagFile},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "document 2")
		require.Contains(t, err.Error(), "empty")
	})

	t.Run("TrailingEmptyDocumentFails", func(t *testing.T) {
		// Validate is stricter than the loader: an empty document in the
		// stream is a spec violation, even after a trailing `---`.
		dagFile := th.CreateDAGFile(t, "trailing_empty_doc.yaml", `
steps:
  - run: echo ok
---
`)

		err := th.RunCommandWithError(t, cmd.Validate(), test.CmdTest{
			Args: []string{"validate", dagFile},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "document 2")
		require.Contains(t, err.Error(), "empty")
	})

	t.Run("OnlyEmptyDocumentsFails", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "only_empty_docs.yaml", `---
---
`)

		err := th.RunCommandWithError(t, cmd.Validate(), test.CmdTest{
			Args: []string{"validate", dagFile},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "empty")
	})

	t.Run("InvalidYAML", func(t *testing.T) {
		// This DAG has invalid YAML syntax
		dagFile := th.CreateDAGFile(t, "invalid_yaml.yaml", `
steps:
  - name: "test"
    run: echo test
  invalid yaml here: [[[
`)

		err := th.RunCommandWithError(t, cmd.Validate(), test.CmdTest{
			Args: []string{"validate", dagFile},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "Validation failed")
	})

	t.Run("ResolvedPathValidationErrorUsesResolvedLocation", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "resolved_path.yaml", `
name: invalid-entrypoint-name
steps:
  - run: echo ok
`)

		err := th.RunCommandWithError(t, cmd.Validate(), test.CmdTest{
			Args: []string{"validate", "resolved_path.yaml"},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "Validation failed for "+dagFile)
		require.NotContains(t, err.Error(), "Validation failed for resolved_path.yaml")
	})

	t.Run("MissingFile", func(t *testing.T) {
		err := th.RunCommandWithError(t, cmd.Validate(), test.CmdTest{
			Args: []string{"validate", "/nonexistent/file.yaml"},
		})
		require.Error(t, err)
		require.Contains(t, err.Error(), "Validation failed")
	})
}

// dagu validate checks each file argument and each DAG file that discovery
// finds in a directory argument, here at any depth, in lexicographic order,
// and a file that two arguments select once. Every file is checked even
// after one fails, and each invalid file writes its own error block to
// stderr.
func TestValidatePaths(t *testing.T) {
	th := test.SetupCommand(t, recursiveDiscovery)

	const (
		validDAG = "steps:\n  - run: echo ok\n"
		// namedDAG is invalid: an entrypoint document must not define name.
		namedDAG  = "name: named\nsteps:\n  - run: echo ok\n"
		nameError = "entrypoint document must not define name"
		testFile  = "cases:\n  - name: smoke\n"
	)
	// failure is the error block of one invalid file.
	type failure struct{ file, line string }
	tests := []struct {
		name string
		// files holds the files to write, by slash path under the test's
		// directory.
		files map[string]string
		// args are paths under the test's directory.
		args []string
		want []failure
		// summary is the last line, written when more than one file is
		// selected.
		summary string
	}{
		{
			name: "Directory",
			files: map[string]string{
				"valid.yaml":           validDAG,
				"a.yaml":               namedDAG,
				"b/invalid.yml":        namedDAG,
				"b/valid.test.yaml":    testFile,
				".hidden/invalid.yaml": namedDAG,
				"notes.txt":            namedDAG,
				// The skills and workspaces directories at the top hold
				// skill files and base configs, not DAGs.
				"skills/s/assets/data.yaml": namedDAG,
				"workspaces/ops/base.yaml":  namedDAG,
			},
			args:    []string{"."},
			want:    []failure{{"a.yaml", nameError}, {"b/invalid.yml", nameError}},
			summary: "3 DAGs: 1 valid, 2 invalid",
		},
		{
			name:    "AllValid",
			files:   map[string]string{"a.yaml": validDAG, "b/c.yml": validDAG, "b/c.test.yml": testFile},
			args:    []string{"."},
			summary: "2 DAGs: 2 valid, 0 invalid",
		},
		{
			name:    "Files",
			files:   map[string]string{"z.yaml": namedDAG, "ok.yaml": validDAG, "a.yaml": namedDAG},
			args:    []string{"z.yaml", "ok.yaml", "a.yaml"},
			want:    []failure{{"a.yaml", nameError}, {"z.yaml", nameError}},
			summary: "3 DAGs: 1 valid, 2 invalid",
		},
		{
			name:  "SelectedTwice",
			files: map[string]string{"sub/a.yaml": namedDAG},
			args:  []string{"sub", "sub/a.yaml"},
			want:  []failure{{"sub/a.yaml", nameError}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range tc.files {
				path := filepath.Join(dir, filepath.FromSlash(name))
				require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
				require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
			}
			args := make([]string, 0, len(tc.args))
			for _, arg := range tc.args {
				args = append(args, filepath.Join(dir, filepath.FromSlash(arg)))
			}

			stderr, err := runValidateCommand(t, th, args...)

			blocks := make([]string, 0, len(tc.want))
			for _, f := range tc.want {
				file := filepath.Join(dir, filepath.FromSlash(f.file))
				blocks = append(blocks, "Error: Validation failed for "+file+"\n- "+f.line+"\n")
			}
			// A blank line separates each error block from the lines around it.
			if tc.summary != "" {
				blocks = append(blocks, tc.summary+"\n")
			}
			assert.Equal(t, strings.Join(blocks, "\n"), stderr)
			if len(tc.want) == 0 {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// A directory argument under which no DAG file is selected is an invalid
// argument, so a mistyped path does not pass, and nothing is validated.
func TestValidateSelectsNothing(t *testing.T) {
	th := test.SetupCommand(t)

	dir := t.TempDir()
	for _, name := range []string{"notes.txt", "release.test.yaml"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("steps: []\n"), 0o600))
	}
	invalid := filepath.Join(t.TempDir(), "invalid.yaml")
	require.NoError(t, os.WriteFile(invalid, []byte("steps: []\n"), 0o600))

	release := filepath.Join(dir, "release.test.yaml")
	for name, tc := range map[string]struct {
		args []string
		want string
	}{
		"EmptyDirectory":   {[]string{invalid, dir}, dir + " has no DAG file"},
		"TestFileArgument": {[]string{invalid, release}, release + ": a test file is not a DAG; run it with dagu test"},
		"NoArgument":       {nil, "requires at least 1 arg(s), only received 0"},
		"UnknownFlag":      {[]string{"--unknown", invalid}, "unknown flag: --unknown"},
	} {
		stderr, err := runValidateCommand(t, th, tc.args...)
		var exit interface{ ExitStatus() int }
		require.ErrorAs(t, err, &exit, name)
		assert.Equal(t, 2, exit.ExitStatus(), name)
		assert.EqualError(t, err, tc.want, name)
		assert.Empty(t, stderr, name)
	}
}

// The skills and workspaces directories at the top of a directory argument
// are skipped without being read, so an unreadable one does not fail it.
func TestValidateSkipsReservedDirectories(t *testing.T) {
	th := test.SetupCommand(t, recursiveDiscovery)

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.yaml"), []byte("steps:\n  - run: echo ok\n"), 0o600))
	for _, name := range []string{"skills", "workspaces"} {
		locked := filepath.Join(dir, name, "locked")
		require.NoError(t, os.MkdirAll(locked, 0o750))
		require.NoError(t, os.Chmod(locked, 0))
		t.Cleanup(func() { _ = os.Chmod(locked, 0o750) })
	}

	stderr, err := runValidateCommand(t, th, dir)
	require.NoError(t, err)
	assert.Empty(t, stderr)
}

// A directory argument that is a symbolic link selects the DAG files under
// its target, named under the argument. Links below it are not followed. A
// file that the target, a link to it, and a link to the file all select is
// validated once, under the path of the first argument.
func TestValidateLinkedDirectory(t *testing.T) {
	th := test.SetupCommand(t)

	const namedDAG = "name: named\nsteps:\n  - run: echo ok\n"
	target := t.TempDir()
	other := t.TempDir()
	for _, path := range []string{filepath.Join(target, "a.yaml"), filepath.Join(other, "b.yaml")} {
		require.NoError(t, os.WriteFile(path, []byte(namedDAG), 0o600))
	}
	linked := filepath.Join(t.TempDir(), "linked")
	alias := filepath.Join(target, "alias.yaml")
	links := map[string]string{
		target:                          linked,
		other:                           filepath.Join(target, "other"),
		filepath.Join(target, "a.yaml"): alias,
	}
	for oldname, newname := range links {
		if err := os.Symlink(oldname, newname); err != nil {
			t.Skipf("symbolic links are unavailable: %v", err)
		}
	}
	failed := func(file string) string {
		return "Error: Validation failed for " + file + "\n- entrypoint document must not define name\n"
	}

	stderr, err := runValidateCommand(t, th, linked)
	require.Error(t, err)
	assert.Equal(t, failed(filepath.Join(linked, "a.yaml")), stderr)

	stderr, err = runValidateCommand(t, th, target, linked, alias)
	require.Error(t, err)
	assert.Equal(t, failed(filepath.Join(target, "a.yaml")), stderr)
}

// A directory argument selects the DAG files that DAG discovery finds with
// the configured options, as dagu test does: only those at the top unless
// dag_discovery.recursive is on, and none in a skipped directory.
func TestValidateDiscoveredDAGs(t *testing.T) {
	const manifest = "apiVersion: apps/v1\nkind: Deployment\n"
	tests := []struct {
		name   string
		mutate func(*config.Config)
		// invalid is set when the manifest is reported as invalid.
		invalid bool
	}{
		{name: "TopLevel", mutate: func(*config.Config) {}},
		{name: "Recursive", mutate: func(cfg *config.Config) { cfg.DAGDiscovery.Recursive = true }, invalid: true},
		{name: "SkipDirectories", mutate: func(cfg *config.Config) {
			cfg.DAGDiscovery.Recursive = true
			cfg.DAGDiscovery.SkipDirs = []string{"k8s"}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			th := test.SetupCommand(t, test.WithConfigMutator(tc.mutate))
			dir := t.TempDir()
			deployment := filepath.Join(dir, "k8s", "deployment.yaml")
			require.NoError(t, os.MkdirAll(filepath.Dir(deployment), 0o750))
			require.NoError(t, os.WriteFile(deployment, []byte(manifest), 0o600))
			require.NoError(t, os.WriteFile(filepath.Join(dir, "deploy.yaml"), []byte("steps:\n  - run: echo ok\n"), 0o600))

			stderr, err := runValidateCommand(t, th, dir)
			if !tc.invalid {
				require.NoError(t, err)
				assert.Empty(t, stderr)
				return
			}
			require.Error(t, err)
			assert.True(t, strings.HasPrefix(stderr, "Error: Validation failed for "+deployment+"\n"), stderr)
		})
	}
}

// A directory argument also validates the child DAG files that its DAG
// files call, in a directory that DAG discovery leaves out too, and a child
// file that cannot be read is an error of its caller. A file argument
// validates that file alone.
func TestValidateCalledChildDAGs(t *testing.T) {
	th := test.SetupCommand(t)

	dir := t.TempDir()
	parent := filepath.Join(dir, "parent.yaml")
	child := filepath.Join(dir, "etl", "daily.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(child), 0o750))
	require.NoError(t, os.WriteFile(parent, []byte("steps:\n  - id: run_etl\n    action: dag.run\n    with:\n      dag: etl/daily\n"), 0o600))
	require.NoError(t, os.WriteFile(child, []byte("steps:\n  - id: load\n    run: echo load\n    depends: [transform]\n"), 0o600))

	stderr, err := runValidateCommand(t, th, dir)
	require.Error(t, err)
	assert.Equal(t, "Error: Validation failed for "+child+
		"\n- field 'depends': step load depends on non-existent step transform (value: transform)\n"+
		"\n2 DAGs: 1 valid, 1 invalid\n", stderr)

	stderr, err = runValidateCommand(t, th, parent)
	require.NoError(t, err)
	assert.Empty(t, stderr)

	// A file that a file argument also names is still a file of the
	// directory, whose children are validated.
	stderr, err = runValidateCommand(t, th, parent, dir)
	require.Error(t, err)
	assert.Equal(t, "Error: Validation failed for "+child+
		"\n- field 'depends': step load depends on non-existent step transform (value: transform)\n"+
		"\n2 DAGs: 1 valid, 1 invalid\n", stderr)

	require.NoError(t, os.Chmod(child, 0))
	t.Cleanup(func() { _ = os.Chmod(child, 0o600) })
	if _, err := os.ReadFile(child); err == nil {
		t.Skip("the file stays readable")
	}
	stderr, err = runValidateCommand(t, th, dir)
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(stderr, "Error: Validation failed for "+parent+"\n- step run_etl: child DAG etl/daily: "), stderr)
}

// A child DAG file that a document of the selected file calls is validated
// too, since the run of that document loads it.
func TestValidateChildOfLocalDAG(t *testing.T) {
	th := test.SetupCommand(t)

	dir := t.TempDir()
	child := filepath.Join(dir, "etl", "daily.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(child), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "parent.yaml"), []byte(
		"steps:\n  - id: run_worker\n    action: dag.run\n    with:\n      dag: worker\n"+
			"---\nname: worker\nsteps:\n  - id: run_etl\n    action: dag.run\n    with:\n      dag: etl/daily\n"), 0o600))
	require.NoError(t, os.WriteFile(child, []byte("steps:\n  - id: load\n    run: echo load\n    depends: [transform]\n"), 0o600))

	stderr, err := runValidateCommand(t, th, dir)
	require.Error(t, err)
	assert.Equal(t, "Error: Validation failed for "+child+
		"\n- field 'depends': step load depends on non-existent step transform (value: transform)\n"+
		"\n2 DAGs: 1 valid, 1 invalid\n", stderr)
}

// A directory that discovery cannot read fails the selection, so a DAG in
// it is not left unchecked. A file symbolic link out of the directory, which
// the symlink setting leaves out, is no error.
func TestValidateDiscoveryErrors(t *testing.T) {
	th := test.SetupCommand(t, recursiveDiscovery)

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.yaml"), []byte("steps:\n  - run: echo ok\n"), 0o600))
	outside := filepath.Join(t.TempDir(), "outside.yaml")
	require.NoError(t, os.WriteFile(outside, []byte("name: named\nsteps:\n  - run: echo ok\n"), 0o600))
	if err := os.Symlink(outside, filepath.Join(dir, "linked.yaml")); err != nil {
		t.Skipf("symbolic links are unavailable: %v", err)
	}

	stderr, err := runValidateCommand(t, th, dir)
	require.NoError(t, err)
	assert.Empty(t, stderr)

	blocked := filepath.Join(dir, "blocked")
	require.NoError(t, os.MkdirAll(blocked, 0o750))
	require.NoError(t, os.Chmod(blocked, 0))
	t.Cleanup(func() { _ = os.Chmod(blocked, 0o750) })
	if _, err := os.ReadDir(blocked); err == nil {
		t.Skip("the directory stays readable")
	}

	_, err = runValidateCommand(t, th, dir)
	var exit interface{ ExitStatus() int }
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, 2, exit.ExitStatus())
	assert.ErrorContains(t, err, "blocked")
}

// recursiveDiscovery turns dag_discovery.recursive on.
var recursiveDiscovery = test.WithConfigMutator(func(cfg *config.Config) { cfg.DAGDiscovery.Recursive = true })

// The warnings and notices of a valid file are plain lines on stderr that
// start with the file: a warning with "warning: ", and a value-reference
// notice ends with its reason. --quiet leaves them out.
func TestValidateNotices(t *testing.T) {
	th := test.SetupCommand(t)

	dagFile := th.CreateDAGFile(t, "notices.yaml", `
steps:
  - id: build
    command: printf 'image=v1\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image
  - id: check
    run: echo ${steps.build.outputs.image} ${context.paths.artifact_dir}
  - id: archive
    run: cp report.csv "${context.paths.artifacts_dir}/"
`)
	// notice matches a value-reference notice, whose message the value
	// package owns.
	notice := func(start, reason string) string {
		return "^" + regexp.QuoteMeta(dagFile+": "+start) + ".* " + regexp.QuoteMeta("(reason: "+reason+")") + "$"
	}

	lines := strings.Split(strings.TrimSuffix(validStderr(t, th, "--show-unresolved", dagFile), "\n"), "\n")
	require.Len(t, lines, 4)
	assert.Equal(t, dagFile+": warning: Deprecated DAG syntax: steps[0].command is deprecated; use run", lines[0])
	assert.Regexp(t, notice("warning: ${context.paths.artifact_dir} was left unchanged", "unknown_context_field"), lines[1])
	assert.Regexp(t, notice("${context.paths.artifacts_dir} was left unchanged", "namespace_unavailable"), lines[2])
	assert.Equal(t, dagFile+": inferred build -> check (steps[1].run)", lines[3])

	assert.Empty(t, validStderr(t, th, "--quiet", "--show-unresolved", dagFile))
}

// With color forced, the error of an invalid file has a bold red "Error:",
// a bold file, and red error lines, a warning has a bold yellow label, a
// notice is dim, and each count of the summary is bold and colored unless it
// is zero. A blank line separates the error block from the lines after it.
// NO_COLOR turns color off over FORCE_COLOR. The test sets environment
// variables, so it does not run in parallel.
func TestValidateColor(t *testing.T) {
	th := test.SetupCommand(t)

	invalid := th.CreateDAGFile(t, "a_named.yaml", "name: named\nsteps:\n  - run: echo ok\n")
	valid := th.CreateDAGFile(t, "b_notices.yaml", `
steps:
  - id: build
    command: printf 'image=v1\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image
  - id: deploy
    run: echo ${steps.build.outputs.image}
`)
	run := func(noColor string) string {
		t.Setenv("NO_COLOR", noColor)
		t.Setenv("FORCE_COLOR", "1")
		t.Setenv("TERM", "")
		stderr, err := runValidateCommand(t, th, invalid, valid)
		require.Error(t, err)
		return stderr
	}

	assert.Equal(t, "\x1b[1;31mError:\x1b[0m Validation failed for \x1b[1m"+invalid+"\x1b[0m\n"+
		"\x1b[31m- entrypoint document must not define name\x1b[0m\n"+
		"\n"+
		valid+": \x1b[1;33mwarning:\x1b[0m Deprecated DAG syntax: steps[0].command is deprecated; use run\n"+
		"\x1b[2m"+valid+": inferred build -> deploy (steps[1].run)\x1b[0m\n"+
		"\x1b[1m2\x1b[0m DAGs: \x1b[1;32m1\x1b[0m valid, \x1b[1;31m1\x1b[0m invalid, \x1b[1;33m1\x1b[0m warning\n", run(""))
	assert.Equal(t, "Error: Validation failed for "+invalid+"\n"+
		"- entrypoint document must not define name\n"+
		"\n"+
		valid+": warning: Deprecated DAG syntax: steps[0].command is deprecated; use run\n"+
		valid+": inferred build -> deploy (steps[1].run)\n"+
		"2 DAGs: 1 valid, 1 invalid, 1 warning\n", run("1"))
}

// An error that spans lines keeps every line under its "- " line, indented
// by two spaces, with no blank line inside it. --quiet leaves out the
// summary along with the warnings, and keeps the errors.
func TestValidateErrorLayout(t *testing.T) {
	th := test.SetupCommand(t)

	typo := th.CreateDAGFile(t, "typo.yaml", "steps:\n  - run: echo ok\n    typo: true\n")
	legacy := th.CreateDAGFile(t, "legacy.yaml", "steps:\n  - command: echo legacy\n")

	stderr, err := runValidateCommand(t, th, typo)
	require.Error(t, err)
	lines := strings.Split(strings.TrimSuffix(stderr, "\n"), "\n")
	require.Greater(t, len(lines), 2, stderr)
	assert.Equal(t, "Error: Validation failed for "+typo, lines[0])
	assert.True(t, strings.HasPrefix(lines[1], "- "), stderr)
	for _, line := range lines[2:] {
		assert.Regexp(t, `^  \S`, line, stderr)
	}

	stderr, err = runValidateCommand(t, th, "--quiet", legacy, typo)
	require.Error(t, err)
	assert.Equal(t, strings.Join(lines, "\n")+"\n", stderr)
}

// validStderr runs dagu validate with args, which must pass, and returns
// its stderr.
func validStderr(t *testing.T, th test.Command, args ...string) string {
	t.Helper()

	stderr, err := runValidateCommand(t, th, args...)
	require.NoError(t, err)
	return stderr
}

// assertContainsAll asserts that text contains each of parts.
func assertContainsAll(t *testing.T, text string, parts ...string) {
	t.Helper()

	for _, part := range parts {
		assert.Contains(t, text, part)
	}
}

// runValidateCommand runs dagu validate with args and returns its stderr.
func runValidateCommand(t *testing.T, th test.Command, args ...string) (string, error) {
	t.Helper()

	command := cmd.Validate()
	var stderr bytes.Buffer
	command.SetErr(&stderr)
	err := th.RunCommandWithError(t, command, test.CmdTest{Args: append([]string{"validate"}, args...)})
	return stderr.String(), err
}
