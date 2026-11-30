// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A DAG named like a test file is an invalid test file, and the report
// suggests a name under which it runs as a DAG.
func TestTestReadsAsDAG(t *testing.T) {
	t.Parallel()

	home := writeInitDAG(t, "smoke.test.yaml", "steps:\n  - run: ./smoke.sh\n")
	testPath := filepath.Join(home, "dags", "smoke.test.yaml")

	stdout, err := runTestCommand(t, home, testPath)
	var exit *exitStatusError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, testExitInvalid, exit.code)
	assert.Contains(t, stdout, "ERROR  "+testReportPath(testPath)+": test file is invalid\n"+
		"       The file reads as a DAG, with steps and no cases, but Dagu treats it as a test file and does not run it as a DAG; rename it, for example to smoke-test.yaml.\n")
}

// selectedDAG is a DAG whose one step runs for real in a case.
const selectedDAG = `
steps:
  - id: note
    action: log.write
    with:
      message: hi
`

// A DAG file argument, or a DAG name resolved under the DAGs directory,
// runs the test files beside the DAG file: <name>.test.yaml and
// <name>.test.yml, whichever exist. A test file that two arguments select
// runs once.
func TestTestDAGArgument(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		// files holds the test files to write, by path under the DAGs
		// directory, each with one passing case named after its path.
		files []string
		// args are the arguments, each one under the DAGs directory when
		// absolute is set.
		args     []string
		absolute bool
		cases    []string
		summary  string
	}{
		{
			name:     "TestYAML",
			files:    []string{"release.test.yaml"},
			args:     []string{"release.yaml"},
			absolute: true,
			cases:    []string{"release.test.yaml"},
			summary:  "Cases: 1 passed\n",
		},
		{
			name:     "BothExtensions",
			files:    []string{"release.test.yaml", "release.test.yml"},
			args:     []string{"release.yaml", "release.test.yml"},
			absolute: true,
			cases:    []string{"release.test.yaml", "release.test.yml"},
			summary:  "Cases: 2 passed\n",
		},
		{
			name:    "Name",
			files:   []string{"release.test.yaml", "release.test.yml"},
			args:    []string{"release"},
			cases:   []string{"release.test.yaml", "release.test.yml"},
			summary: "Cases: 2 passed\n",
		},
		{
			name:    "NestedName",
			files:   []string{"etl/daily.test.yaml"},
			args:    []string{"etl/daily"},
			cases:   []string{"etl/daily.test.yaml"},
			summary: "Cases: 1 passed\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			home := writeInitDAG(t, "release.yaml", selectedDAG)
			dags := filepath.Join(home, "dags")
			writeTestFile(t, filepath.Join(dags, "etl", "daily.yaml"), selectedDAG)
			for _, file := range tt.files {
				writeTestFile(t, filepath.Join(dags, file), passingCase(file))
			}
			args := tt.args
			if tt.absolute {
				args = nil
				for _, arg := range tt.args {
					args = append(args, filepath.Join(dags, arg))
				}
			}

			stdout, err := runTestCommand(t, home, args...)
			require.NoError(t, err)
			var lines []string
			for _, c := range tt.cases {
				lines = append(lines, "PASS   "+testReportPath(filepath.Join(dags, c))+": "+c+"  ")
			}
			assertInOrder(t, stdout, append(lines, tt.summary)...)
		})
	}
}

func TestTestDAGArgumentCaseAlias(t *testing.T) {
	t.Parallel()

	home := writeInitDAG(t, "release.yaml", selectedDAG)
	dags := filepath.Join(home, "dags")
	testFile := filepath.Join(dags, "release.test.yaml")
	alias := filepath.Join(dags, "Release.test.yaml")
	writeTestFile(t, testFile, passingCase("release"))

	want := "Cases: 1 passed\n"
	if _, err := os.Stat(alias); os.IsNotExist(err) {
		// On case-sensitive filesystems these names select two separate tests.
		writeTestFile(t, filepath.Join(dags, "Release.yaml"), selectedDAG)
		writeTestFile(t, alias, passingCase("Release"))
		want = "Cases: 2 passed\n"
	} else {
		require.NoError(t, err)
	}

	stdout, err := runTestCommand(t, home, dags, alias)
	require.NoError(t, err)
	assert.Contains(t, stdout, want)
}

// A DAG file or DAG name without a test file beside its DAG file, and an
// argument that is neither a path nor a DAG name, exit with status 2 and
// run nothing. A missing test file's error names the command that writes
// one.
func TestTestDAGArgumentInvalid(t *testing.T) {
	t.Parallel()

	home := writeInitDAG(t, "release.yaml", selectedDAG)
	dags := filepath.Join(home, "dags")
	dagPath := filepath.Join(dags, "release.yaml")
	for arg, want := range map[string]string{
		dagPath:   dagPath + " has no test file; write one with: dagu test --init " + dagPath,
		"release": "release has no test file; write one with: dagu test --init " + dagPath,
		"missing": "missing does not exist, and the DAGs directory " + dags + " has no DAG of that name",
	} {
		stdout, err := runTestCommand(t, home, arg)
		var exit *exitStatusError
		require.ErrorAs(t, err, &exit, arg)
		assert.Equal(t, testExitInvalid, exit.code, arg)
		assert.EqualError(t, err, want)
		assert.Empty(t, stdout, arg)
	}
}

// An argument that is an existing path is a path, even when a DAG of the
// same name exists. The test changes the working directory, so it does not
// run in parallel.
func TestTestPathWinsOverName(t *testing.T) {
	home := writeInitDAG(t, "release.yaml", selectedDAG)
	dags := filepath.Join(home, "dags")
	writeTestFile(t, filepath.Join(dags, "release.test.yaml"), passingCase("named"))
	writeTestFile(t, filepath.Join(dags, "nightly.yaml"), selectedDAG)
	writeTestFile(t, filepath.Join(dags, "nightly.test.yaml"), passingCase("named"))
	work := t.TempDir()
	writeTestFile(t, filepath.Join(work, "release.yaml"), selectedDAG)
	writeTestFile(t, filepath.Join(work, "release.test.yaml"), passingCase("file"))
	writeTestFile(t, filepath.Join(work, "nightly", "smoke.yaml"), selectedDAG)
	writeTestFile(t, filepath.Join(work, "nightly", "smoke.test.yaml"), passingCase("directory"))
	t.Chdir(work)

	for arg, want := range map[string]string{
		"release.yaml": "PASS   release.test.yaml: file  ",
		"nightly":      "PASS   nightly/smoke.test.yaml: directory  ",
	} {
		stdout, err := runTestCommand(t, home, arg)
		require.NoError(t, err, arg)
		assert.Contains(t, stdout, want, arg)
		assert.NotContains(t, stdout, "named", arg)
	}
}

// A directory argument that is a symbolic link selects the test files under
// its target, reported under the argument. Links below it are not followed.
// A test file that the target and the link both select runs once, under the
// path of the first argument.
func TestTestLinkedDirectory(t *testing.T) {
	t.Parallel()

	home := writeInitDAG(t, "release.yaml", selectedDAG)
	dags := filepath.Join(home, "dags")
	writeTestFile(t, filepath.Join(dags, "release.test.yaml"), passingCase("release"))
	other := t.TempDir()
	writeTestFile(t, filepath.Join(other, "release.test.yaml"), passingCase("other"))
	linked := filepath.Join(t.TempDir(), "linked")
	for target, link := range map[string]string{dags: linked, other: filepath.Join(dags, "other")} {
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symbolic links are unavailable: %v", err)
		}
	}

	stdout, err := runTestCommand(t, home, linked)
	require.NoError(t, err)
	assertInOrder(t, stdout,
		"PASS   "+testReportPath(filepath.Join(linked, "release.test.yaml"))+": release  ",
		"Cases: 1 passed\n",
	)

	stdout, err = runTestCommand(t, home, dags, linked)
	require.NoError(t, err)
	assertInOrder(t, stdout,
		"PASS   "+testReportPath(filepath.Join(dags, "release.test.yaml"))+": release  ",
		"Cases: 1 passed\n",
	)
}

// A directory argument, and the DAGs directory without an argument, also
// select the DAG files under them that no selected test file tests, beside
// it or through dag. Each loads as a tested DAG loads: one that fails is an
// invalid file, and one that loads is counted as a DAG without tests. The
// skills and workspaces directories at the top hold no DAG file.
func TestTestUntestedDAGs(t *testing.T) {
	t.Parallel()

	home := writeInitDAG(t, "release.yaml", selectedDAG)
	dags := filepath.Join(home, "dags")
	for name, content := range map[string]string{
		"release.test.yaml":            passingCase("release"),
		"etl/daily.yaml":               selectedDAG,
		"suite.test.yaml":              "dag: etl/daily.yaml\n" + passingCase("daily"),
		"notes.yaml":                   selectedDAG,
		"broken.yaml":                  selectedDAG + "typo: true\n",
		"skills/s/assets/data.yaml":    "users: [alice]\n",
		"workspaces/ops/base.yaml":     "typo: true\n",
		".hidden/broken.yaml":          "typo: true\n",
		"etl/notes.txt":                "typo: true\n",
		"etl/.archive/old/broken.yaml": "typo: true\n",
	} {
		writeTestFile(t, filepath.Join(dags, filepath.FromSlash(name)), content)
	}
	broken := testReportPath(filepath.Join(dags, "broken.yaml"))
	notes := testReportPath(filepath.Join(dags, "notes.yaml"))

	for name, args := range map[string][]string{"Directory": {dags}, "NoArgument": nil} {
		stdout, err := runTestCommand(t, home, args...)
		var exit *exitStatusError
		require.ErrorAs(t, err, &exit, name)
		assert.Equal(t, testExitInvalid, exit.code, name)
		assertInOrder(t, stdout,
			"PASS   "+testReportPath(filepath.Join(dags, "release.test.yaml"))+": release  ",
			"PASS   "+testReportPath(filepath.Join(dags, "suite.test.yaml"))+": daily  ",
			"ERROR  "+broken+": DAG does not load\n       DAG: unknown field \"typo\". Did you mean \"type\"?\n",
			"Cases: 2 passed\nDAGs: 1 does not load, 1 has no tests\n",
		)
		assert.Equal(t, 1, strings.Count(stdout, "ERROR"), name)
	}

	stdout, err := runTestCommand(t, home, "--format", "json", dags)
	require.Error(t, err)
	var report struct {
		InvalidFiles []struct {
			File string `json:"file"`
		} `json:"invalid_files"`
		UntestedDAGs []string `json:"untested_dags"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &report))
	require.Len(t, report.InvalidFiles, 1)
	assert.Equal(t, broken, report.InvalidFiles[0].File)
	assert.Equal(t, []string{notes}, report.UntestedDAGs)

	stdout, err = runTestCommand(t, home, "--format", "junit", dags)
	require.Error(t, err)
	assert.Contains(t, stdout, `<testsuite name="`+broken+`" tests="1" failures="0" errors="1"`)
	assert.NotContains(t, stdout, notes)
}

// The DAG files of a directory are the ones DAG discovery finds with the
// configured options, the DAGs the server loads: only those at the top
// unless dag_discovery.recursive is on, and none in a skipped directory. A
// manifest beside the DAGs is then no invalid file, nor is a link out of the
// directory whose target is gone, which the server does not follow. Test
// files are found at any depth.
func TestTestDiscoveredDAGs(t *testing.T) {
	t.Parallel()

	const manifest = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: deploy\n"
	tests := []struct {
		name   string
		config string
		// invalid is set when the manifest is reported as invalid.
		invalid bool
	}{
		{name: "TopLevel"},
		{name: "Recursive", config: "dag_discovery:\n  recursive: true\n", invalid: true},
		{name: "SkipDirectories", config: "dag_discovery:\n  recursive: true\n  skip_directories: [k8s]\n"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			home := writeInitDAG(t, "deploy.yaml", selectedDAG)
			require.NoError(t, os.WriteFile(filepath.Join(home, "config.yaml"), []byte("debug: false\n"+tc.config), 0o600))
			dags := filepath.Join(home, "dags")
			writeTestFile(t, filepath.Join(dags, "k8s", "deployment.yaml"), manifest)
			writeTestFile(t, filepath.Join(dags, "etl", "deploy.test.yaml"), "dag: ../deploy.yaml\n"+passingCase("deploy"))
			if err := os.Symlink(filepath.Join(t.TempDir(), "gone.yaml"), filepath.Join(dags, "gone.yaml")); err != nil {
				t.Skipf("symbolic links are unavailable: %v", err)
			}
			passed := "PASS   " + testReportPath(filepath.Join(dags, "etl", "deploy.test.yaml")) + ": deploy  "
			manifestPath := testReportPath(filepath.Join(dags, "k8s", "deployment.yaml"))

			for name, args := range map[string][]string{"NoArgument": nil, "Directory": {dags}} {
				stdout, err := runTestCommand(t, home, args...)
				if !tc.invalid {
					require.NoError(t, err, name)
					assertInOrder(t, stdout, passed, "Cases: 1 passed\n")
					assert.NotContains(t, stdout, manifestPath, name)
					continue
				}
				var exit *exitStatusError
				require.ErrorAs(t, err, &exit, name)
				assert.Equal(t, testExitInvalid, exit.code, name)
				assertInOrder(t, stdout, passed, "ERROR  "+manifestPath+": DAG does not load\n", "Cases: 1 passed\nDAGs: 1 does not load\n")
			}
		})
	}
}

// A child DAG that a selected DAG calls is checked as a DAG without tests,
// also in a directory that DAG discovery leaves out, since the run of the
// caller loads it. A child of a tested DAG is checked too.
func TestTestCalledChildDAGs(t *testing.T) {
	t.Parallel()

	const (
		parent      = "steps:\n  - id: run_etl\n    action: dag.run\n    with:\n      dag: etl/daily\n"
		parentTest  = "default_mock: {}\ncases:\n  - name: runs\n    expect:\n      status: succeeded\n"
		validChild  = "steps:\n  - id: load\n    run: echo load\n"
		brokenChild = "steps:\n  - id: load\n    run: echo load\n    depends: [transform]\n"
	)
	tests := []struct {
		name string
		// child is the content of etl/daily.yaml, which is not written when
		// empty.
		child  string
		tested bool
		// unreadable makes etl/daily.yaml unreadable.
		unreadable bool
		// want are the lines of the report, in order, with <parent> and
		// <child> for the report paths of the two DAG files.
		want    []string
		invalid bool
	}{
		{
			name:    "BrokenChild",
			child:   brokenChild,
			want:    []string{"ERROR  <child>: DAG does not load\n       ", "Cases: 0 passed\nDAGs: 1 does not load, 1 has no tests\n"},
			invalid: true,
		},
		{
			name:  "ValidChild",
			child: validChild,
			want:  []string{"Cases: 0 passed\nDAGs: 2 have no tests\n"},
		},
		{
			name:    "TestedCaller",
			child:   brokenChild,
			tested:  true,
			want:    []string{"PASS ", "ERROR  <child>: DAG does not load\n", "Cases: 1 passed\nDAGs: 1 does not load\n"},
			invalid: true,
		},
		{
			name:    "UnparsableChild",
			child:   "steps: [\n",
			want:    []string{"ERROR  <child>: DAG does not load\n       ", "Cases: 0 passed\nDAGs: 1 does not load, 1 has no tests\n"},
			invalid: true,
		},
		{
			// A child file that cannot be read names no DAG to check, so the
			// caller, whose run fails, is reported.
			name:       "UnreadableChild",
			child:      validChild,
			unreadable: true,
			want:       []string{"ERROR  <parent>: DAG does not load\n       step run_etl: child DAG etl/daily: ", "Cases: 0 passed\nDAGs: 1 does not load\n"},
			invalid:    true,
		},
		{
			// A child that no file holds is left to the run.
			name: "MissingChild",
			want: []string{"Cases: 0 passed\nDAGs: 1 has no tests\n"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			home := writeInitDAG(t, "parent.yaml", parent)
			dags := filepath.Join(home, "dags")
			child := filepath.Join(dags, "etl", "daily.yaml")
			if tc.child != "" {
				writeTestFile(t, child, tc.child)
			}
			if tc.unreadable {
				require.NoError(t, os.Chmod(child, 0))
				t.Cleanup(func() { _ = os.Chmod(child, 0o600) })
				if _, err := os.ReadFile(child); err == nil {
					t.Skip("the file stays readable")
				}
			}
			if tc.tested {
				writeTestFile(t, filepath.Join(dags, "parent.test.yaml"), parentTest)
			}
			paths := strings.NewReplacer(
				"<parent>", testReportPath(filepath.Join(dags, "parent.yaml")),
				"<child>", testReportPath(child),
			)
			want := make([]string, 0, len(tc.want))
			for _, line := range tc.want {
				want = append(want, paths.Replace(line))
			}

			stdout, err := runTestCommand(t, home)
			assertInOrder(t, stdout, want...)
			if !tc.invalid {
				require.NoError(t, err)
				return
			}
			var exit *exitStatusError
			require.ErrorAs(t, err, &exit)
			assert.Equal(t, testExitInvalid, exit.code)
		})
	}
}

// Discovery skips the skills directory (Spec 096), also as Skills where
// the file system ignores case and serves it for skills. Where it does
// not, Skills is an ordinary directory and its files are checked.
func TestTestSkillsDirectoryCase(t *testing.T) {
	t.Parallel()

	home := writeInitDAG(t, "deploy.yaml", selectedDAG)
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.yaml"), []byte("debug: false\ndag_discovery:\n  recursive: true\n"), 0o600))
	dags := filepath.Join(home, "dags")
	asset := filepath.Join(dags, "Skills", "s", "assets", "data.yaml")
	writeTestFile(t, asset, "users: [alice]\n")
	_, err := os.Stat(filepath.Join(dags, "skills"))
	ignoresCase := err == nil

	stdout, err := runTestCommand(t, home, dags)
	if ignoresCase {
		require.NoError(t, err)
		assert.Equal(t, "Cases: 0 passed\nDAGs: 1 has no tests\n", stdout)
		return
	}
	require.Error(t, err)
	assert.Contains(t, stdout, "ERROR  "+testReportPath(asset)+": DAG does not load\n")
}

// --run and --update leave the DAGs without tests checked and unchanged.
func TestTestUntestedDAGFlags(t *testing.T) {
	t.Parallel()

	home := writeInitDAG(t, "release.yaml", selectedDAG)
	dags := filepath.Join(home, "dags")
	writeTestFile(t, filepath.Join(dags, "release.test.yaml"), passingCase("release"))
	writeTestFile(t, filepath.Join(dags, "notes.yaml"), selectedDAG)

	for _, flag := range []string{"--run=nothing", "--update"} {
		stdout, err := runTestCommand(t, home, flag, dags)
		require.NoError(t, err, flag)
		assert.Contains(t, stdout, "\nDAGs: 1 has no tests\n", flag)
		assertFileContent(t, filepath.Join(dags, "notes.yaml"), selectedDAG)
	}
}

// A directory argument under which nothing is selected is an invalid
// argument, so a mistyped path does not pass. Without an argument, a DAGs
// directory that holds nothing selects nothing and passes.
func TestTestSelectsNothing(t *testing.T) {
	t.Parallel()

	home := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(home, "config.yaml"), []byte("skip_examples: true\n"), 0o600))
	require.NoError(t, os.MkdirAll(filepath.Join(home, "dags"), 0o750))
	empty := t.TempDir()
	writeTestFile(t, filepath.Join(empty, "notes.txt"), "not a DAG\n")

	stdout, err := runTestCommand(t, home, empty)
	var exit *exitStatusError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, testExitInvalid, exit.code)
	assert.EqualError(t, err, empty+" has no test file or DAG file")
	assert.Empty(t, stdout)

	stdout, err = runTestCommand(t, home)
	require.NoError(t, err)
	assert.Equal(t, "Cases: 0 passed\n", stdout)

	// The base config is not a DAG, so a directory that holds only it
	// selects nothing.
	baseConfig := filepath.Join(empty, "base.yaml")
	writeTestFile(t, baseConfig, "env:\n  - REGION: eu\n")
	config := filepath.Join(home, "config.yaml")
	require.NoError(t, os.WriteFile(config, []byte("skip_examples: true\npaths:\n  base_config: "+baseConfig+"\n"), 0o600))
	_, err = runTestCommand(t, home, empty)
	assert.EqualError(t, err, empty+" has no test file or DAG file")
}

// --run and --update apply to the test files that a DAG argument selects as
// they do to a test file argument.
func TestTestDAGArgumentFlags(t *testing.T) {
	t.Parallel()

	t.Run("Run", func(t *testing.T) {
		t.Parallel()

		home := writeInitDAG(t, "release.yaml", selectedDAG)
		testPath := filepath.Join(home, "dags", "release.test.yaml")
		writeTestFile(t, testPath, passingCase("first")+"  - name: second\n    expect:\n      status: succeeded\n")

		stdout, err := runTestCommand(t, home, "--run", "second", "release")
		require.NoError(t, err)
		assert.Contains(t, stdout, "PASS   "+testReportPath(testPath)+": second  ")
		assert.NotContains(t, stdout, "first")
	})

	t.Run("Update", func(t *testing.T) {
		t.Parallel()

		home := writeInitDAG(t, "release.yaml", selectedDAG)
		testPath := filepath.Join(home, "dags", "release.test.yaml")
		writeTestFile(t, testPath, "cases:\n  - name: stale\n    expect:\n      status: failed\n")

		stdout, err := runTestCommand(t, home, "--update", filepath.Join(home, "dags", "release.yaml"))
		require.NoError(t, err)
		assertInOrder(t, stdout, "PASS   "+testReportPath(testPath)+": stale  ", "       Expect updated.\n")
		assertFileContent(t, testPath, "cases:\n  - name: stale\n    expect:\n      status: succeeded\n      steps:\n        note: succeeded\n")
	})
}

// passingCase returns a test file with one case named name that passes.
func passingCase(name string) string {
	return "cases:\n  - name: " + name + "\n    expect:\n      status: succeeded\n"
}

// writeTestFile writes content to path, creating its directory.
func writeTestFile(t *testing.T, path, content string) {
	t.Helper()

	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}
