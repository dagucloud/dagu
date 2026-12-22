// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec002_schema_test

import (
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
)

func TestValidate(t *testing.T) {
	t.Parallel()

	validCases := []string{
		"minimal_valid.yaml",
		"inline_subdag_valid.yaml",
	}
	for _, file := range validCases {
		t.Run(file, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)

			result := dagu.Run("validate", file)
			result.ExpectExitCode(0)
			result.ExpectStdout("")
			result.ExpectStderr("")
			dagu.ExpectNoFile("executed.txt")
		})
	}

	invalidCases := []struct {
		name        string
		file        string
		stderrParts []string
	}{
		{
			name:        "invalid yaml is forbidden",
			file:        "invalid_yaml.yaml",
			stderrParts: []string{"yaml"},
		},
		{
			name:        "no non-empty document is forbidden",
			file:        "no_non_empty_document.yaml",
			stderrParts: []string{"empty"},
		},
		{
			name:        "entrypoint name is forbidden",
			file:        "entrypoint_name_forbidden.yaml",
			stderrParts: []string{"entrypoint", "name"},
		},
		{
			name:        "steps mapping is forbidden",
			file:        "steps_mapping_forbidden.yaml",
			stderrParts: []string{"steps", "sequence"},
		},
		{
			name:        "missing steps is forbidden",
			file:        "missing_steps.yaml",
			stderrParts: []string{"steps"},
		},
		{
			name:        "empty steps is forbidden",
			file:        "empty_steps.yaml",
			stderrParts: []string{"steps", "non-empty"},
		},
		{
			name:        "unknown root field is forbidden",
			file:        "unknown_root_field.yaml",
			stderrParts: []string{`DAG: unknown field "unknown".`},
		},
		{
			name:        "unknown action names the step and the close action",
			file:        "unknown_action.yaml",
			stderrParts: []string{`Step "fetch": unknown action "http.reqest". Did you mean "http.request"?`},
		},
		{
			name:        "mistyped required key of with",
			file:        "mistyped_with_key.yaml",
			stderrParts: []string{`Step "fetch" with: unknown field "metod". Did you mean "method"?`},
		},
		{
			name:        "unknown dependency suggests the close step",
			file:        "unknown_dependency.yaml",
			stderrParts: []string{`step deploy depends on non-existent step biuld. Did you mean "build"?`},
		},
		{
			name:        "duplicate root key is forbidden",
			file:        "duplicate_root_keys.yaml",
			stderrParts: []string{"already defined"},
		},
		{
			name:        "empty document is forbidden",
			file:        "empty_document.yaml",
			stderrParts: []string{"document 2", "empty"},
		},
		{
			name:        "empty document between documents is forbidden",
			file:        "empty_document_between.yaml",
			stderrParts: []string{"document 2", "empty"},
		},
		{
			name:        "later document name is required",
			file:        "later_document_without_name.yaml",
			stderrParts: []string{"document 2", "name"},
		},
		{
			name:        "duplicate document names are forbidden",
			file:        "duplicate_document_names.yaml",
			stderrParts: []string{"child", "unique"},
		},
	}
	for _, tc := range invalidCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)

			result := dagu.Run("validate", tc.file)
			result.ExpectExitCode(1)
			result.ExpectStdout("")
			result.ExpectStderrContains(tc.stderrParts...)
			result.ExpectStderrNotContains("Usage:")
			dagu.ExpectNoFile("executed.txt")
		})
	}
}

// dagu validate takes several files and directories. A directory selects
// the DAG files under it and skips test files, every selected file is
// validated, each error prints an ERROR line with its file, and a summary
// counts the files when more than one is selected.
func TestValidateSeveralFiles(t *testing.T) {
	t.Parallel()

	const (
		validDAG = "steps:\n  - run: echo ok\n"
		// namedDAG is invalid: the entrypoint document must not define name.
		namedDAG  = "name: deploy\nsteps:\n  - run: echo ok\n"
		nameError = "entrypoint document must not define name\n"
		testFile  = "cases:\n  - name: smoke\n    expect:\n      status: succeeded\n"
	)
	failed := func(file, line string) string {
		return "ERROR  " + filepath.FromSlash(file) + ": " + line
	}

	t.Run("directory reports only its invalid DAG", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		dagu.WriteFile("workflows/valid.yaml", validDAG)
		dagu.WriteFile("workflows/invalid.yaml", namedDAG)
		dagu.WriteFile("workflows/valid.test.yaml", testFile)

		result := dagu.Run("validate", "workflows")
		result.ExpectExitCode(1)
		result.ExpectStdout("")
		result.ExpectStderr(failed("workflows/invalid.yaml", nameError) + "\nDAGs: 1 valid, 1 invalid\n")
	})

	t.Run("valid DAGs print only the summary", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		dagu.WriteFile("workflows/valid.yaml", validDAG)
		dagu.WriteFile("workflows/etl/daily.yml", validDAG)
		dagu.WriteFile("workflows/valid.test.yaml", testFile)

		result := dagu.Run("validate", "workflows/", "minimal_valid.yaml")
		result.ExpectExitCode(0)
		result.ExpectStdout("")
		result.ExpectStderr("DAGs: 2 valid\n")
	})

	t.Run("each invalid file argument prints its own error", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)

		result := dagu.Run("validate", "entrypoint_name_forbidden.yaml", "empty_steps.yaml")
		result.ExpectExitCode(1)
		result.ExpectStdout("")
		result.ExpectStderr(failed("empty_steps.yaml", "entrypoint document steps must be a non-empty sequence\n") +
			failed("entrypoint_name_forbidden.yaml", nameError) + "\nDAGs: 0 valid, 2 invalid\n")
	})

	// A test file argument is an invalid argument, so nothing is validated.
	t.Run("test file argument is not a DAG", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		dagu.WriteFile("workflows/release.yaml", namedDAG)
		dagu.WriteFile("workflows/release.test.yaml", testFile)

		result := dagu.Run("validate", "workflows/release.yaml", "workflows/release.test.yaml")
		result.ExpectExitCode(2)
		result.ExpectStdout("")
		// The error names a file argument as given, so the separator stays /
		// on Windows.
		result.ExpectStderr("Error: workflows/release.test.yaml: a test file is not a DAG; run it with dagu test\n")
	})

	// A directory selects the DAG files that DAG discovery finds with the
	// configured settings, the DAGs the server loads, as dagu test does. A
	// manifest in a subdirectory is validated only with recursive discovery.
	t.Run("directory follows DAG discovery", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		dagu.WriteFile("workflows/valid.yaml", validDAG)
		dagu.WriteFile("workflows/k8s/deployment.yaml", "apiVersion: apps/v1\nkind: Deployment\n")

		result := dagu.Run("validate", "workflows")
		result.ExpectExitCode(0)
		result.ExpectStderr("")

		result = dagu.RunWithEnv([]string{"DAGU_DAG_DISCOVERY_RECURSIVE=true"}, "validate", "workflows")
		result.ExpectExitCode(1)
		result.ExpectStderr(failed("workflows/k8s/deployment.yaml", "entrypoint document must define steps\n") +
			"\nDAGs: 1 valid, 1 invalid\n")
	})

	// A directory argument also validates the child DAG files that its DAG
	// files call, though discovery leaves out their directory. A file
	// argument validates that file alone.
	t.Run("directory validates called child DAGs", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		dagu.WriteFile("workflows/release.yaml", "steps:\n  - id: run_etl\n    action: dag.run\n    with:\n      dag: etl/daily\n")
		dagu.WriteFile("workflows/etl/daily.yaml", "steps:\n  - id: load\n    run: echo load\n    depends: [transform]\n")

		result := dagu.Run("validate", "workflows")
		result.ExpectExitCode(1)
		result.ExpectStderr(failed("workflows/etl/daily.yaml",
			"field 'depends': step load depends on non-existent step transform (value: transform)\n") +
			"\nDAGs: 1 valid, 1 invalid\n")

		result = dagu.Run("validate", "workflows/release.yaml")
		result.ExpectExitCode(0)
		result.ExpectStderr("")
	})

	// A mistyped path does not pass: a directory argument that selects no
	// DAG file is an invalid argument, and nothing is validated.
	t.Run("directory without DAG files is an invalid argument", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		dagu.WriteFile("workflows/release.test.yaml", testFile)
		dagu.WriteFile("workflows/skills/s/assets/data.yaml", namedDAG)

		result := dagu.Run("validate", "empty_steps.yaml", "workflows")
		result.ExpectExitCode(2)
		result.ExpectStdout("")
		result.ExpectStderr("Error: workflows has no DAG file\n")
	})
}

// Errors, warnings, and the summary go to a pipe uncolored, also with CI
// variables set. FORCE_COLOR colors their labels and counts without changing
// their text, also under TERM=dumb, and NO_COLOR wins over it.
func TestValidateColor(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	dagu.WriteFile("workflows/a.yaml", "name: deploy\nsteps:\n  - run: echo ok\n")
	dagu.WriteFile("workflows/b.yaml", "steps:\n  - command: echo legacy\n")
	invalid, legacy := filepath.FromSlash("workflows/a.yaml"), filepath.FromSlash("workflows/b.yaml")
	// The harness sets NO_COLOR, which each run clears unless env sets it.
	run := func(want string, env ...string) {
		t.Helper()
		result := dagu.RunWithEnv(append([]string{"NO_COLOR=", "TERM=", "FORCE_COLOR=", "CLICOLOR_FORCE="}, env...),
			"validate", "workflows")
		result.ExpectExitCode(1)
		result.ExpectStdout("")
		result.ExpectStderr(want)
	}

	const deprecation = `: Step "1": command is deprecated. Use run.`
	plain := "ERROR  " + invalid + ": entrypoint document must not define name\n" +
		"WARN   " + legacy + deprecation + "\n" +
		"\n" +
		"DAGs: 1 valid, 1 invalid, 1 with warnings\n"
	run(plain)
	run(plain, "CI=true", "GITHUB_ACTIONS=true")
	run(plain, "NO_COLOR=1", "FORCE_COLOR=1")
	run(plain, "FORCE_COLOR=false")
	colored := "\x1b[1;31mERROR\x1b[0m  " + invalid + ": entrypoint document must not define name\n" +
		"\x1b[1;33mWARN\x1b[0m   " + legacy + deprecation + "\n" +
		"\n" +
		"DAGs: \x1b[1;32m1\x1b[0m valid, \x1b[1;31m1\x1b[0m invalid, \x1b[1;33m1\x1b[0m with warnings\n"
	run(colored, "FORCE_COLOR=1")
	run(colored, "CLICOLOR_FORCE=1")
	run(colored, "TERM=dumb", "FORCE_COLOR=1")
}

// Only validation rejects a name in the entrypoint document. Running such a
// DAG still works and uses the name, so DAGs written before the rule keep
// running.
func TestStartAcceptsEntrypointName(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)

	result := dagu.Run("start", "entrypoint_name_run.yaml")
	result.ExpectExitCode(0)
	dagu.ExpectFileContent("dag-name.txt", "deploy\n")
}
