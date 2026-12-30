// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/cmd"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestValidateCommand(t *testing.T) {
	t.Parallel()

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
		assertContainsAll(t, validStderr(t, th, dagFile), "WARN   "+dagFile+": ", "working_dir", "review")
	})

	// Only the first step warns: the second has a working_dir, and the path
	// of the third has a reference.
	t.Run("PathBesideDAG", func(t *testing.T) {
		dir := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(dir, "scripts"), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "scripts", "load.sh"), nil, 0o600))
		dagFile := filepath.Join(dir, "etl.yaml")
		require.NoError(t, os.WriteFile(dagFile, []byte(`steps:
  - id: load
    run: ./scripts/load.sh --all
  - id: again
    working_dir: .
    run: ./scripts/load.sh
  - id: other
    run: ./${DIR}/load.sh
`), 0o600))

		assert.Equal(t, "WARN   "+dagFile+`: Step "load": scripts/load.sh is not in the folder of the run. It is beside the DAG.`+"\n"+
			`       Write "$DAG_DIR/scripts/load.sh".`+"\n", validStderr(t, th, dagFile))
	})

	t.Run("DAGDirInSandbox", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "dag_dir_sandbox.yaml", `steps:
  - id: load
    sandbox: { name: dev }
    run: sh "$DAG_DIR/scripts/load.sh"
`)

		assert.Equal(t, "WARN   "+dagFile+`: The DAG uses DAG_DIR, but the sandbox of step "load" does not have the folder of the DAG.`+"\n"+
			"       Name the files that the DAG needs, such as: dependencies: [scripts].\n", validStderr(t, th, dagFile))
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

		assert.Equal(t, "WARN   "+dagFile+`: Step "1": command is deprecated. Use run.`+"\n", validStderr(t, th, dagFile))
	})

	t.Run("LegacySyntaxOfLocalDAGWarnsOnce", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "legacy_syntax_local.yaml", `
steps:
  - run: echo ok
---
name: child
steps:
  - id: fetch
    command: echo legacy
`)

		assert.Equal(t, "WARN   "+dagFile+`: Step "fetch" of DAG "child": command is deprecated. Use run.`+"\n", validStderr(t, th, dagFile))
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
			"NOTE   "+dagFile+": ${context.paths.artifacts_dir}", "(reason: namespace_unavailable).")
	})

	t.Run("UnknownContextFieldIsReported", func(t *testing.T) {
		dagFile := th.CreateDAGFile(t, "unknown_context_field.yaml", `
steps:
  - id: archive
    run: cp report.csv "${context.paths.artifact_dir}/"
`)

		assertContainsAll(t, validStderr(t, th, dagFile),
			"WARN   "+dagFile+": ${context.paths.artifact_dir}", "(reason: unknown_context_field).")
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

		assert.Empty(t, validStderr(t, th, dagFile))
		assert.Equal(t, "NOTE   "+dagFile+": build -> deploy is inferred from steps[1].run.\n", validStderr(t, th, "-v", dagFile))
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
	t.Parallel()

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
			summary: "DAGs: 1 valid, 2 invalid",
		},
		{
			name:    "AllValid",
			files:   map[string]string{"a.yaml": validDAG, "b/c.yml": validDAG, "b/c.test.yml": testFile},
			args:    []string{"."},
			summary: "DAGs: 2 valid",
		},
		{
			name:    "Files",
			files:   map[string]string{"z.yaml": namedDAG, "ok.yaml": validDAG, "a.yaml": namedDAG},
			args:    []string{"z.yaml", "ok.yaml", "a.yaml"},
			want:    []failure{{"a.yaml", nameError}, {"z.yaml", nameError}},
			summary: "DAGs: 1 valid, 2 invalid",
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
				blocks = append(blocks, "ERROR  "+file+": "+f.line+"\n")
			}
			want := strings.Join(blocks, "")
			// A blank line comes before the summary.
			if tc.summary != "" && want != "" {
				want += "\n"
			}
			if tc.summary != "" {
				want += tc.summary + "\n"
			}
			assert.Equal(t, want, stderr)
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
	t.Parallel()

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
	t.Parallel()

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
	t.Parallel()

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
		return "ERROR  " + file + ": entrypoint document must not define name\n"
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
	t.Parallel()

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
			assert.True(t, strings.HasPrefix(stderr, "ERROR  "+deployment+": "), stderr)
		})
	}
}

// A directory argument also validates the child DAG files that its DAG
// files call, in a directory that DAG discovery leaves out too, and a child
// file that cannot be read is an error of its caller. A file argument
// validates that file alone.
func TestValidateCalledChildDAGs(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)

	dir := namespaceSubdir(t, th)
	parent := filepath.Join(dir, "parent.yaml")
	child := filepath.Join(dir, "etl", "daily.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(child), 0o750))
	require.NoError(t, os.WriteFile(parent, []byte("steps:\n  - id: run_etl\n    action: dag.run\n    with:\n      dag: etl/daily\n"), 0o600))
	require.NoError(t, os.WriteFile(child, []byte("steps:\n  - id: load\n    run: echo load\n    depends: [transform]\n"), 0o600))

	stderr, err := runValidateCommand(t, th, dir)
	require.Error(t, err)
	assert.Equal(t, "ERROR  "+child+": field 'depends': step load depends on non-existent step transform (value: transform)\n"+
		"\nDAGs: 1 valid, 1 invalid\n", stderr)

	stderr, err = runValidateCommand(t, th, parent)
	require.NoError(t, err)
	assert.Empty(t, stderr)

	// A file that a file argument also names is still a file of the
	// directory, whose children are validated.
	stderr, err = runValidateCommand(t, th, parent, dir)
	require.Error(t, err)
	assert.Equal(t, "ERROR  "+child+": field 'depends': step load depends on non-existent step transform (value: transform)\n"+
		"\nDAGs: 1 valid, 1 invalid\n", stderr)

	require.NoError(t, os.Chmod(child, 0))
	t.Cleanup(func() { _ = os.Chmod(child, 0o600) })
	if _, err := os.ReadFile(child); err == nil {
		t.Skip("the file stays readable")
	}
	stderr, err = runValidateCommand(t, th, dir)
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(stderr, "ERROR  "+parent+": step run_etl: child DAG etl/daily: "), stderr)
}

// A child DAG file that a document of the selected file calls is validated
// too, since the run of that document loads it.
func TestValidateChildOfLocalDAG(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)

	dir := namespaceSubdir(t, th)
	child := filepath.Join(dir, "etl", "daily.yaml")
	require.NoError(t, os.MkdirAll(filepath.Dir(child), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "parent.yaml"), []byte(
		"steps:\n  - id: run_worker\n    action: dag.run\n    with:\n      dag: worker\n"+
			"---\nname: worker\nsteps:\n  - id: run_etl\n    action: dag.run\n    with:\n      dag: etl/daily\n"), 0o600))
	require.NoError(t, os.WriteFile(child, []byte("steps:\n  - id: load\n    run: echo load\n    depends: [transform]\n"), 0o600))

	stderr, err := runValidateCommand(t, th, dir)
	require.Error(t, err)
	assert.Equal(t, "ERROR  "+child+": field 'depends': step load depends on non-existent step transform (value: transform)\n"+
		"\nDAGs: 1 valid, 1 invalid\n", stderr)
}

// A directory that discovery cannot read fails the selection, so a DAG in
// it is not left unchecked. A file symbolic link out of the directory, which
// the symlink setting leaves out, is no error.
func TestValidateDiscoveryErrors(t *testing.T) {
	t.Parallel()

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

// The warnings and notes of a valid file are lines on stderr with the file:
// a WARN line for a warning, and a NOTE line for a runtime-only reference
// with --show-unresolved, and for an inferred dependency with -v. A
// value-reference line ends with its reason. --quiet leaves them out.
func TestValidateNotices(t *testing.T) {
	t.Parallel()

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
	// reference matches a value-reference line, whose message the value
	// package owns.
	reference := func(label, start, reason string) string {
		return "^" + regexp.QuoteMeta(label+dagFile+": "+start) + ".* " + regexp.QuoteMeta("(reason: "+reason+").") + "$"
	}

	lines := strings.Split(strings.TrimSuffix(validStderr(t, th, "--show-unresolved", "-v", dagFile), "\n"), "\n")
	require.Len(t, lines, 4)
	assert.Equal(t, "WARN   "+dagFile+`: Step "build": command is deprecated. Use run.`, lines[0])
	assert.Regexp(t, reference("WARN   ", "${context.paths.artifact_dir} was left unchanged", "unknown_context_field"), lines[1])
	assert.Regexp(t, reference("NOTE   ", "${context.paths.artifacts_dir} was left unchanged", "namespace_unavailable"), lines[2])
	assert.Equal(t, "NOTE   "+dagFile+": build -> check is inferred from steps[1].run.", lines[3])

	assert.Len(t, strings.Split(strings.TrimSuffix(validStderr(t, th, dagFile), "\n"), "\n"), 2)
	assert.Empty(t, validStderr(t, th, "--quiet", "--show-unresolved", "-v", dagFile))
}

// With color forced, ERROR is bold red, WARN bold yellow, and a NOTE line
// dim, and each count of the summary is bold and colored. Only the labels
// and counts are colored. NO_COLOR turns color off over FORCE_COLOR. The
// test sets environment variables, so it does not run in parallel.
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
		stderr, err := runValidateCommand(t, th, "-v", invalid, valid)
		require.Error(t, err)
		return stderr
	}

	assert.Equal(t, "\x1b[1;31mERROR\x1b[0m  "+invalid+": entrypoint document must not define name\n"+
		"\x1b[1;33mWARN\x1b[0m   "+valid+`: Step "build": command is deprecated. Use run.`+"\n"+
		"\x1b[2mNOTE   "+valid+": build -> deploy is inferred from steps[1].run.\x1b[0m\n"+
		"\n"+
		"DAGs: \x1b[1;32m1\x1b[0m valid, \x1b[1;31m1\x1b[0m invalid, \x1b[1;33m1\x1b[0m with warnings\n", run(""))
	assert.Equal(t, "ERROR  "+invalid+": entrypoint document must not define name\n"+
		"WARN   "+valid+`: Step "build": command is deprecated. Use run.`+"\n"+
		"NOTE   "+valid+": build -> deploy is inferred from steps[1].run.\n"+
		"\n"+
		"DAGs: 1 valid, 1 invalid, 1 with warnings\n", run("1"))
}

// Each unknown field of a file is an ERROR line of its own. --quiet leaves
// out the warnings and the summary, and keeps the errors.
func TestValidateUnknownFields(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)

	legacy := th.CreateDAGFile(t, "legacy.yaml", "steps:\n  - command: echo legacy\n")
	typo := th.CreateDAGFile(t, "typo.yaml", "steps:\n  - id: backup\n    run: ./backup.sh\n    depnds: [x]\n    zzzz: 1\n")
	errorLines := "ERROR  " + typo + `: Step "backup": unknown field "depnds". Did you mean "depends"?` + "\n" +
		"ERROR  " + typo + `: Step "backup": unknown field "zzzz".` + "\n"

	stderr, err := runValidateCommand(t, th, typo)
	require.Error(t, err)
	assert.Equal(t, errorLines, stderr)

	stderr, err = runValidateCommand(t, th, "--quiet", legacy, typo)
	require.Error(t, err)
	assert.Equal(t, errorLines, stderr)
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

// namespaceSubdir returns a new directory in the default namespace's DAG
// directory. A child DAG resolves only among the files of its caller's
// namespace and the library, so a caller and its child lie there.
func namespaceSubdir(t *testing.T, th test.Command) string {
	t.Helper()

	dir := filepath.Join(th.Config.Paths.DAGsDir, "pipelines")
	require.NoError(t, os.MkdirAll(dir, 0o750))
	return dir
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

// A path in paths.a2a_dir validates publishing files against the whole
// publishing set, exits 1 for an invalid one, and never runs a DAG.
func TestValidatePublishing(t *testing.T) {
	t.Parallel()

	th := test.SetupCommand(t)
	agents := filepath.Join(th.Config.Paths.DAGsDir, "a2a")
	th.CreateDAGFile(t, "incident.yaml", "params:\n  - PROMPT: hi\nsteps:\n  - run: echo ${PROMPT}\n")
	th.CreateDAGFile(t, "other.yaml", "steps:\n  - run: echo ok\n")
	require.NoError(t, os.MkdirAll(agents, 0o750))
	put := func(name, content string) string {
		path := filepath.Join(agents, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		return path
	}
	good := put("incident-diagnostics.yaml", "dag: incident\ntags: [ops]\ntext_param: PROMPT\n")

	t.Run("ValidFileAndDirectory", func(t *testing.T) {
		assert.Empty(t, validStderr(t, th, good))
		assert.Empty(t, validStderr(t, th, agents))
		retired := put("retired.yaml", "dag: other\nretired: true\n")
		defer func() { require.NoError(t, fileutil.Remove(retired)) }()
		assert.NotContains(t, validStderr(t, th, agents), "ERROR")
	})

	for name, tc := range map[string]struct{ file, content, want string }{
		"UnknownField":     {"unknown.yaml", "dag: other\nextra: 1\n", `unknown field "extra"`},
		"MissingDAGField":  {"nodag.yaml", "name: x\n", "dag is required"},
		"MissingDAG":       {"gone.yaml", "dag: nonexistent\n", `dag "nonexistent"`},
		"UndeclaredParam":  {"param.yaml", "dag: other\ntext_param: PROMPT\n", `text_param "PROMPT" is not a parameter`},
		"LongID":           {strings.Repeat("a", 65) + ".yaml", "dag: other\n", "at most 64 characters"},
		"InvalidID":        {"bad id.yaml", "dag: other\n", "must match"},
		"WrongExtension":   {"x.yml", "dag: other\n", "must end in .yaml"},
		"DuplicateDAG":     {"dup.yaml", "dag: incident\nretired: true\n", "published by more than one file"},
		"InvalidType":      {"type.yaml", "dag: other\nretired: maybe\n", ""},
		"MultipleDocument": {"docs.yaml", "dag: other\n---\ndag: other\n", "one YAML document"},
	} {
		t.Run(name, func(t *testing.T) {
			path := put(tc.file, tc.content)
			defer func() { require.NoError(t, fileutil.Remove(path)) }()
			for _, arg := range []string{path, agents} {
				stderr, err := runValidateCommand(t, th, arg)
				require.Error(t, err)
				var exit interface{ ExitStatus() int }
				assert.False(t, errors.As(err, &exit), "an invalid file exits 1, not 2")
				assert.Contains(t, stderr, "ERROR  "+path+": ")
				assert.Contains(t, stderr, tc.want)
			}
		})
	}

	t.Run("MixedWithDAGs", func(t *testing.T) {
		dag := th.CreateDAGFile(t, "mixed.yaml", "steps:\n  - run: echo ok\n")
		stderr := validStderr(t, th, dag, good)
		assert.Contains(t, stderr, "DAGs: 2 valid")
	})

	t.Run("DirectoryThenItsFileIsReportedOnce", func(t *testing.T) {
		bad := put("a-first.yaml", "dag: nonexistent\n")
		defer func() { require.NoError(t, fileutil.Remove(bad)) }()
		stderr, err := runValidateCommand(t, th, agents, bad)
		require.Error(t, err)
		assert.Equal(t, 1, strings.Count(stderr, "ERROR  "+bad+": "))
		assert.Contains(t, stderr, "DAGs: 1 valid, 1 invalid")
	})

	t.Run("MissingPathIsNotAPublishingFile", func(t *testing.T) {
		_, err := runValidateCommand(t, th, filepath.Join(agents, "missing.yaml"))
		require.Error(t, err)
		assert.NotContains(t, err.Error(), "publishing file")
	})

	t.Run("DanglingLinkIsAnInvalidPublishingFile", func(t *testing.T) {
		link := filepath.Join(agents, "dangling.yaml")
		if err := os.Symlink(filepath.Join(agents, "nowhere"), link); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
		defer func() { require.NoError(t, fileutil.Remove(link)) }()
		stderr, err := runValidateCommand(t, th, link)
		require.Error(t, err)
		var exit interface{ ExitStatus() int }
		assert.False(t, errors.As(err, &exit), "an invalid file exits 1, not 2")
		assert.Contains(t, stderr, "ERROR  "+link+": ")
	})

	t.Run("BadPublishingArgumentExitsBeforeValidatingDAGs", func(t *testing.T) {
		notes := put("notes.txt", "not a publishing file")
		defer func() { require.NoError(t, fileutil.Remove(notes)) }()
		invalid := th.CreateDAGFile(t, "invalid-first.yaml", "steps: []\n")
		stderr, err := runValidateCommand(t, th, invalid, notes)
		var exit interface{ ExitStatus() int }
		require.ErrorAs(t, err, &exit)
		assert.Equal(t, 2, exit.ExitStatus())
		assert.Empty(t, stderr, "no file is validated or reported")
	})

	t.Run("EmptyDirectory", func(t *testing.T) {
		require.NoError(t, fileutil.Remove(good))
		defer put("incident-diagnostics.yaml", "dag: incident\n")
		_, err := runValidateCommand(t, th, agents)
		require.ErrorContains(t, err, "has no publishing file")
	})
}
