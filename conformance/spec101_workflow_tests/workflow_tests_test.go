// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec101_workflow_tests_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

// leftovers match what no case may leave: the *.ran file that each fixture
// command creates where it runs, in the project for a params[].eval and in
// workflows/ for the rest, and the working directory and redirect file of
// uploader.yaml. A case runs no command it does not list under real, and
// without a real step writes nothing outside its case directory.
var leftovers = []string{"*.ran", "workflows/*.ran", "workflows/missing-workdir", "workflows/result.txt"}

// Each case runs a fixture of Spec 101's examples. Retry and repeat
// intervals of 30 seconds or more fit only because no case waits for them.
func TestWorkflowTests(t *testing.T) {
	t.Parallel()

	cases := []struct {
		file string
		exit int
		// lines are report lines that stdout holds in this order.
		lines []string
	}{
		{"release.test.yaml", 0, []string{
			"PASS   workflows/release.test.yaml: deploys the built image  ",
			"PASS   workflows/release.test.yaml: a failed build stops the deploy  ",
			"\nCases: 2 passed\n",
		}},
		{"failing.test.yaml", 1, []string{
			"FAIL   workflows/failing.test.yaml: a failed build skips the deploy  ",
			"       Run: expected status succeeded, got failed.\n",
			"       Step \"deploy\": expected status skipped, got aborted.\n",
			"       Step \"build\": expected 2 attempts, got 1.\n",
			"\nCases: 0 passed, 1 failed\n",
		}},
		// The param service has an eval without command substitution, so
		// no line names it.
		{"ship.test.yaml", 2, []string{
			"ERROR  workflows/ship.test.yaml: ships\n",
			"       Param \"build_date\" is computed by a command.\n",
			"       Step \"deploy\" runs ssh.run but has no mock.\n",
			"       Step \"hook\" runs http.request but has no mock.\n",
			"       Step \"summary\" runs chat.completion but has no mock.\n",
			"       Step \"lint\" runs a command but has no mock.\n",
			"       Step \"lint\" has a precondition that runs a command.\n",
			"       Step \"handler_on.failure\" runs mail.send but has no mock.\n",
			`       Add this to the case:
         params:
           build_date: ""
         mocks:
           deploy: {}
           hook: {}
           summary: {}
           lint:
             precondition: met
           handler_on.failure: {}
`,
			"PASS   workflows/ship.test.yaml: handling every source ships  ",
			"\nCases: 1 passed, 1 error\n",
		}},
		{"inputs.test.yaml", 2, []string{
			"ERROR  workflows/inputs.test.yaml: a param dagu start rejects is invalid\n       ",
			"\nCases: 2 passed, 1 error\n",
		}},
		{"default.test.yaml", 2, []string{
			"PASS   workflows/default.test.yaml: every step succeeds by default  ",
			"ERROR  workflows/default.test.yaml: a mock without its declared output is invalid\n       Field mocks.build.outputs ",
			"\nCases: 2 passed, 1 error\n",
		}},
		{"change.test.yaml", 0, []string{"\nCases: 4 passed\n"}},
		{"migrate.test.yaml", 2, []string{
			"ERROR  workflows/migrate.test.yaml: an unscripted DAG precondition is invalid\n       The DAG has a precondition that runs a command.\n",
			"\nCases: 2 passed, 1 error\n",
		}},
		{"poll.test.yaml", 2, []string{
			"PASS   workflows/poll.test.yaml: polls until nothing is pending  ",
			"ERROR  workflows/poll.test.yaml: a result without condition is invalid\n       Step \"poll\" ",
			"ERROR  workflows/poll.test.yaml: an unbounded side-effect-free step is invalid\n       Step \"idle\" ",
			"PASS   workflows/poll.test.yaml: without a limit the results bound a mocked step  ",
			"FAIL   workflows/poll.test.yaml: without a limit an unmocked step fails the case  ",
			"       Step \"tick\": repeat limit 0 leaves the step continuous; mock it with results.\n",
		}},
		{"window.test.yaml", 2, []string{
			"       Step \"choose_window\" waits for values the test does not give.\n",
			"         mocks:\n           choose_window:\n             review:\n",
			"\nCases: 2 passed, 1 error\n",
		}},
		{"gate.test.yaml", 2, []string{
			"PASS   workflows/gate.test.yaml: an approved release is announced  ",
			"       Step \"announce\" waits for values the test does not give.\n",
			"         mocks:\n           announce:\n",
			"             review:\n",
			"\nCases: 2 passed, 1 error\n",
		}},
		{"episodes.test.yaml", 2, []string{
			"PASS   workflows/episodes.test.yaml: a mocked foreach succeeds without expanding items  ",
			"ERROR  workflows/episodes.test.yaml: a foreach with a command body is invalid\n       Body step \"one\" of step \"summarize\" ",
		}},
		{"parent.test.yaml", 2, []string{
			"PASS   workflows/parent.test.yaml: a real child of side-effect-free steps runs in the case  ",
			"ERROR  workflows/parent.test.yaml: a real child with a command step is invalid\n       In child DAG \"child\", which step \"call\" runs for real, step \"write\" ",
		}},
		{"service.test.yaml", 0, []string{"\nCases: 2 passed\n"}},
		{"publish.test.yaml", 2, []string{
			"PASS   workflows/publish.test.yaml: a case without a real step needs no secret  ",
			"ERROR  workflows/publish.test.yaml: a real step needs every secret\n       Secret \"API_TOKEN\" ",
			"       Add this to the test file:\n",
		}},
		{"nightly.test.yaml", 0, []string{"PASS   workflows/nightly.test.yaml: the second run attempt succeeds  "}},
		{"uploader.test.yaml", 0, []string{"PASS   workflows/uploader.test.yaml: failing tests send mail  "}},
		// A stream assertion reads the last execution, so the first try of
		// the retried check is not in its stdout.
		{"report.test.yaml", 1, []string{
			"PASS   workflows/report.test.yaml: the summary reports the count  ",
			"PASS   workflows/report.test.yaml: a failed check sends one mail  ",
			"FAIL   workflows/report.test.yaml: every failed assertion is reported  ",
			"       Run: expected 2 attempts, got 1.\n",
			"       Step \"count\": output \"files\" is \"3\", expected \"03\".\n",
			"       Step \"count\": output \"stats\" is {\"files\":3,\"lines\":40}, expected {\"lines\":41}.\n",
			"       Step \"summary\": stdout does not contain \"4 files\".\n",
			"       Step \"summary\": stderr does not match \"error\".\n",
			"       Notifications: expected none, got mail_on.failure to oncall@example.com.\n",
			"\nCases: 2 passed, 1 failed\n",
		}},
		// The mocked deploy is checked against the command it would have
		// run, with the mocked tag in it, and notify against its with
		// inputs, the secret as its placeholder.
		{"called.test.yaml", 2, []string{
			"PASS   workflows/called.test.yaml: deploys the built image  ",
			"FAIL   workflows/called.test.yaml: a wrong tag reaches the deploy  ",
			`       Step "deploy": called with touch deploy.ran "v1.2.4", expected it to contain "v1.2.3".` + "\n",
			"ERROR  workflows/called.test.yaml: an action step takes no run\n",
			"       Field expect.steps.notify.called_with.run is set, but the step runs action http.request, which takes no run; assert with.\n",
			"\nCases: 1 passed, 1 failed, 1 error\n",
		}},
		{"smoke.test.yaml", 2, []string{"ERROR  workflows/smoke.test.yaml: test file is invalid\n", "rename", "\nCases: 0 passed\nTest files: 1 is invalid\n"}},
		{"compile.test.yaml", 2, []string{"ERROR  workflows/compile.test.yaml: test file is invalid\n", "Spec 033"}},
	}

	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("test", "workflows/"+tc.file)
			result.ExpectExitCode(tc.exit)
			expectLines(t, result.Stdout(), tc.lines...)
			result.ExpectStdoutNotContains("param service")
			for _, pattern := range leftovers {
				matches, err := filepath.Glob(dagu.ProjectPath(pattern))
				require.NoError(t, err)
				require.Empty(t, matches)
			}
		})
	}
}

// -v adds the steps the default mock replaced, the waits approved
// automatically, and the notifications a case would have sent, which the
// report leaves out without it.
func TestWorkflowTestVerbose(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ file, line string }{
		{"default.test.yaml", "       Default mock: build, deploy.\n"},
		{"gate.test.yaml", "       Approved automatically: release.\n"},
		{"uploader.test.yaml", "       Would send mail_on.failure to oncall@example.com.\n"},
	} {
		t.Run(tc.file, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			verbose := dagu.Run("test", "-v", "workflows/"+tc.file)
			require.Contains(t, verbose.Stdout(), tc.line)
			plain := dagu.Run("test", "workflows/"+tc.file)
			require.NotContains(t, plain.Stdout(), tc.line)
		})
	}
}

// A DAG with a step no case asserts and a handler no case reaches has a COVER
// line, which -v details and --run leaves out. The JSON report holds the
// same gaps.
func TestWorkflowTestCoverage(t *testing.T) {
	t.Parallel()

	const headline = "COVER  workflows/gaps.yaml: 1 not reached, 1 reached but unasserted\n"
	const file = "workflows/gaps.test.yaml"

	t.Run("text", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		result := dagu.Run("test", file)
		result.ExpectExitCode(0)
		expectLines(t, result.Stdout(), "PASS   "+file, headline, "\nCases: 1 passed\n")
		require.NotContains(t, result.Stdout(), "Not reached:")
	})

	t.Run("verbose", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		result := dagu.Run("test", "-v", file)
		result.ExpectExitCode(0)
		expectLines(t, result.Stdout(), headline,
			"       Not reached: handler_on.failure.\n",
			"       Reached but unasserted: publish.\n",
			"\nCases: 1 passed\n")
	})

	t.Run("json", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		result := dagu.Run("test", "--format", "json", file)
		result.ExpectExitCode(0)
		require.Contains(t, result.Stdout(),
			`"coverage":[{"dag":"workflows/gaps.yaml","not_reached":["handler_on.failure"],"unasserted":["publish"]}]`)
	})

	t.Run("run skips the report", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		result := dagu.Run("test", "--run", "builds", file)
		result.ExpectExitCode(0)
		require.NotContains(t, result.Stdout(), "COVER")
		jsonResult := dagu.Run("test", "--format", "json", "--run", "builds", file)
		jsonResult.ExpectExitCode(0)
		require.NotContains(t, jsonResult.Stdout(), `"coverage"`)
	})
}

// The fix an invalid case prints, pasted into its test file, makes the case
// valid (RFC 020 criterion 42). The case is the file's last entry, so its
// fields end the file. The JSON report holds the same fix.
func TestWorkflowTestFix(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("test", "workflows/fix.test.yaml")
	result.ExpectExitCode(2)
	fix := pastedBlock(t, result.Stdout(), "       Add this to the case:\n")
	fileFix := pastedBlock(t, result.Stdout(), "       Add this to the test file:\n")

	report := decodeReport(t, dagu.Run("test", "--format", "json", "workflows/fix.test.yaml").Stdout())
	require.Equal(t, fix, report.Cases[0].Fix)
	require.Equal(t, fileFix, report.Cases[0].FileFix)

	original, err := os.ReadFile(dagu.ProjectPath("workflows/fix.test.yaml"))
	require.NoError(t, err)
	var caseFields strings.Builder
	for line := range strings.Lines(fix) {
		caseFields.WriteString("    " + line)
	}
	dagu.WriteFile("workflows/fix.test.yaml", fileFix+string(original)+caseFields.String())

	result = dagu.Run("test", "workflows/fix.test.yaml")
	result.ExpectExitCode(0)
	expectLines(t, result.Stdout(), "PASS   workflows/fix.test.yaml: every source is unhandled  ")
	for _, pattern := range leftovers {
		matches, err := filepath.Glob(dagu.ProjectPath(pattern))
		require.NoError(t, err)
		require.Empty(t, matches)
	}
}

// The text report goes to a pipe without color, also with CI variables set.
// FORCE_COLOR colors it without changing its text, NO_COLOR wins over it,
// and the JSON and JUnit reports stay the same. The one case of
// fix.test.yaml is invalid, so every run reports the same.
func TestWorkflowTestColor(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	// The harness sets NO_COLOR, which each run clears unless env sets it.
	run := func(format string, env ...string) string {
		t.Helper()
		result := dagu.RunWithEnv(append([]string{"NO_COLOR=", "TERM=", "FORCE_COLOR=", "CLICOLOR_FORCE="}, env...),
			"test", "--format", format, "workflows/fix.test.yaml")
		result.ExpectExitCode(2)
		return result.Stdout()
	}

	plain := run("text")
	require.NotContains(t, plain, "\x1b")
	require.Equal(t, plain, run("text", "CI=true", "GITHUB_ACTIONS=true"))
	require.Equal(t, plain, run("text", "NO_COLOR=1", "FORCE_COLOR=1"))
	colored := run("text", "FORCE_COLOR=1")
	expectLines(t, colored,
		"\x1b[1;31mERROR\x1b[0m  workflows/fix.test.yaml: every source is unhandled\n       Param ",
		"\n       \x1b[36mAdd this to the case:\x1b[0m\n         \x1b[36m",
		"\nCases: \x1b[1m0\x1b[0m passed, \x1b[1;31m1\x1b[0m error\n",
	)
	require.Equal(t, plain, regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(colored, ""))
	for _, format := range []string{"json", "junit"} {
		require.Equal(t, run(format), run(format, "FORCE_COLOR=1"), format)
	}
}

// dagu test --init writes a test file whose case passes, and never replaces
// one (RFC 020 criterion 43). The file starts with default_mock: {}, and
// mocks holds only the sources it leaves unhandled, such as the step
// precondition of migrate.yaml. No fixture command runs.
func TestWorkflowTestInit(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		written string
	}{
		{"release", `default_mock: {}
cases:
  - name: initial
    expect:
      status: succeeded
      steps:
        build: succeeded
        deploy: succeeded
`},
		{"migrate", `default_mock: {}
mocks:
  migrate:
    precondition: met
cases:
  - name: initial
    precondition: met
    expect:
      status: succeeded
      steps:
        migrate: succeeded
        notify: succeeded
`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag, testFile := "workflows/"+tc.name+".yaml", "workflows/"+tc.name+".test.yaml"
			dagu := harness.NewRunner(t)
			require.NoError(t, os.Remove(dagu.ProjectPath(testFile)))

			result := dagu.Run("test", "--init", dag)
			result.ExpectExitCode(0)
			result.ExpectStdout(testFile + "\n")
			dagu.ExpectFileContent(testFile, tc.written)

			result = dagu.Run("test", testFile)
			result.ExpectExitCode(0)
			expectLines(t, result.Stdout(), "PASS   "+testFile+": initial  ", "Cases: 1 passed\n")

			result = dagu.Run("test", "--init", dag)
			result.ExpectExitCode(2)
			result.ExpectStdout("")
			result.ExpectStderrContains(testFile + " already exists")
			dagu.ExpectFileContent(testFile, tc.written)
			for _, pattern := range leftovers {
				matches, err := filepath.Glob(dagu.ProjectPath(pattern))
				require.NoError(t, err)
				require.Empty(t, matches)
			}
		})
	}
}

// dagu test --update rewrites a case's stale exact facts from its run and
// keeps the stdout assertion as written, which still fails (RFC 020
// criterion 43). The comment and the case that already holds its run's
// facts stay as they are, the next run reports only the stdout assertion,
// and a second update changes nothing.
func TestWorkflowTestUpdate(t *testing.T) {
	t.Parallel()

	const mocks = `# Cases of release.yaml. The build broke after they were written.
mocks:
  build:
    exit_code: 1
    stdout: compile error
    outputs:
      image_tag: v1.2.3
  deploy: {}
cases:
`
	const holds = `  - name: a failed build stops the deploy
    expect:
      status: failed
      steps:
        build: failed
        deploy: aborted
`
	dagu := harness.NewRunner(t)
	dagu.WriteFile("workflows/release.test.yaml", mocks+`  - name: the build passes
    expect:
      status: succeeded  # before the build broke
      steps:
        build:
          status: succeeded
          stdout:
            contains: build ok
`+holds)
	const updated = mocks + `  - name: the build passes
    expect:
      status: failed  # before the build broke
      steps:
        build:
          status: failed
          stdout:
            contains: build ok
        deploy: aborted
` + holds
	const stdoutFailure = "       Step \"build\": stdout does not contain \"build ok\".\n"

	result := dagu.Run("test", "--update", "workflows/release.test.yaml")
	result.ExpectExitCode(1)
	expectLines(t, result.Stdout(),
		"FAIL   workflows/release.test.yaml: the build passes  ", stdoutFailure, "       Expect updated.\n",
		"PASS   workflows/release.test.yaml: a failed build stops the deploy  ", "       Expect unchanged.\n")
	dagu.ExpectFileContent("workflows/release.test.yaml", updated)

	result = dagu.Run("test", "workflows/release.test.yaml")
	result.ExpectExitCode(1)
	expectLines(t, result.Stdout(), "FAIL   workflows/release.test.yaml: the build passes  ", stdoutFailure,
		"PASS   workflows/release.test.yaml: a failed build stops the deploy  ", "Cases: 1 passed, 1 failed\n")

	result = dagu.Run("test", "--update", "--format", "json", "workflows/release.test.yaml")
	result.ExpectExitCode(1)
	report := decodeReport(t, result.Stdout())
	require.Len(t, report.Cases, 2)
	require.Equal(t, "unchanged", report.Cases[0].Update)
	require.Equal(t, "unchanged", report.Cases[1].Update)
	dagu.ExpectFileContent("workflows/release.test.yaml", updated)
	for _, pattern := range leftovers {
		matches, err := filepath.Glob(dagu.ProjectPath(pattern))
		require.NoError(t, err)
		require.Empty(t, matches)
	}
}

// The example "A Value From the Host": --update writes no value that the
// run took from the host. The report masks it and names the env entry to
// set, and a case that sets the entry is rewritten.
func TestWorkflowTestUpdateHostValues(t *testing.T) {
	t.Parallel()

	const hostToken = "spec101-host-token"
	const kept = `mocks:
  sync: {}
cases:
  - name: the host token reaches the sync
    expect:
      steps:
        sync:
          called_with:
            env:
              TOKEN: test-token
  - name: the case sets the token
    env:
      TOKEN: test-token
    expect:
      steps:
        sync:
          called_with:
            env:
              TOKEN: `
	dagu := harness.NewRunner(t)
	dagu.WriteFile("workflows/sync.yaml", "env:\n  - TOKEN: ${SYNC_TOKEN}\nsteps:\n  - id: sync\n    run: ./sync.sh\n")
	dagu.WriteFile("workflows/sync.test.yaml", kept+"old-token\n")

	result := dagu.RunWithEnv([]string{"SYNC_TOKEN=" + hostToken}, "test", "--update", "workflows/sync.test.yaml")
	result.ExpectExitCode(1)
	expectLines(t, result.Stdout(),
		"FAIL   workflows/sync.test.yaml: the host token reaches the sync  ",
		`       Step "sync": variable "TOKEN" is "*******", expected "test-token".`+"\n",
		"       Step \"sync\" variable \"TOKEN\" kept as written because it holds the value of host variable SYNC_TOKEN; set TOKEN under env.\n",
		"       Expect unchanged.\n",
		"PASS   workflows/sync.test.yaml: the case sets the token  ", "       Expect updated.\n")
	require.NotContains(t, result.Stdout(), hostToken)
	dagu.ExpectFileContent("workflows/sync.test.yaml", kept+"test-token\n")

	result = dagu.RunWithEnv([]string{"SYNC_TOKEN=" + hostToken}, "test", "--update", "--format", "json", "workflows/sync.test.yaml")
	result.ExpectExitCode(1)
	require.NotContains(t, result.Stdout(), hostToken)
	report := decodeReport(t, result.Stdout())
	require.Len(t, report.Cases, 2)
	require.Equal(t, []jsonKept{{Step: "sync", Field: "called_with.env.TOKEN", Variables: []string{"SYNC_TOKEN"}, Env: []string{"TOKEN"}}}, report.Cases[0].UpdateKept)
	dagu.ExpectFileContent("workflows/sync.test.yaml", kept+"test-token\n")
}

// --init takes one DAG file, and neither --update nor a flag that selects or
// reports cases. An invalid argument exits with status 2 and writes nothing.
func TestWorkflowTestInitArguments(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		args   []string
		stderr string
	}{
		"test file":      {[]string{"workflows/gate.test.yaml"}, "is a test file"},
		"not a DAG file": {[]string{"workflows"}, "is not a DAG file"},
		"two files":      {[]string{"workflows/release.yaml", "workflows/gate.yaml"}, "exactly one DAG file"},
		"run":            {[]string{"--run", "initial", "workflows/release.yaml"}, "--run cannot be used with --init"},
		"keep":           {[]string{"--keep", "workflows/release.yaml"}, "--keep cannot be used with --init"},
		"json":           {[]string{"--format", "json", "workflows/release.yaml"}, "--format json cannot be used with --init"},
		"update":         {[]string{"--update", "workflows/release.yaml"}, "--update cannot be used with --init"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			require.NoError(t, os.Remove(dagu.ProjectPath("workflows/release.test.yaml")))
			result := dagu.Run(append([]string{"test", "--init"}, tc.args...)...)
			result.ExpectExitCode(2)
			result.ExpectStdout("")
			result.ExpectStderrContains(tc.stderr)
			dagu.ExpectNoFile("workflows/release.test.yaml")
		})
	}
}

// A case reads and writes nothing in the configured data directory, and its
// case directory is removed when it ends.
func TestWorkflowTestIsolation(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	dagu.Mkdir("tmp")
	tmp := dagu.ProjectPath("tmp")
	env := []string{"DAGU_HOME=" + dagu.ProjectPath("home"), "TMPDIR=" + tmp, "TMP=" + tmp, "TEMP=" + tmp}
	// The first command sets up the configured home.
	dagu.RunWithEnv(env, "test", "workflows/release.test.yaml").ExpectExitCode(0)
	before := snapshot(t, dagu.ProjectPath("home"))

	dagu.RunWithEnv(env, "test", "workflows/release.test.yaml", "workflows/gate.test.yaml").ExpectExitCode(2)

	require.Equal(t, before, snapshot(t, dagu.ProjectPath("home")))
	entries, err := os.ReadDir(tmp)
	require.NoError(t, err)
	require.Empty(t, entries)
}

func TestWorkflowTestSelection(t *testing.T) {
	t.Parallel()

	// Files run in the order of their report paths. A file named twice runs
	// once, and a directory whose name starts with . is skipped.
	selected := []string{
		"PASS   selection/nested/two.test.yml: two  ",
		"PASS   selection/one.test.yaml: one  ",
		"Cases: 2 passed\n",
	}

	t.Run("arguments", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		result := dagu.Run("test", "selection/one.test.yaml", "selection")
		result.ExpectExitCode(0)
		expectLines(t, result.Stdout(), selected...)
		result.ExpectStdoutNotContains("three")
	})

	t.Run("DAGs directory without arguments", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		result := dagu.RunWithEnv([]string{"DAGU_DAGS_DIR=" + dagu.ProjectPath("selection")}, "test")
		result.ExpectExitCode(0)
		expectLines(t, result.Stdout(), selected...)
	})

	// A directory argument that selects nothing is an invalid argument, so a
	// mistyped path does not pass.
	t.Run("nothing selected", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		dagu.Mkdir("empty")
		result := dagu.Run("test", "empty")
		result.ExpectExitCode(2)
		result.ExpectStdout("")
		result.ExpectStderrContains("empty has no test file or DAG file")
	})

	t.Run("empty DAGs directory without arguments", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		dagu.Mkdir("empty")
		result := dagu.RunWithEnv([]string{"DAGU_DAGS_DIR=" + dagu.ProjectPath("empty")}, "test")
		result.ExpectExitCode(0)
		result.ExpectStdout("Cases: 0 passed\n")
	})
}

// A directory also selects its DAG files without tests. One that fails to
// load is an invalid file, and one that loads is counted, so a broken DAG
// without a test file fails dagu test.
func TestWorkflowTestDAGsWithoutTests(t *testing.T) {
	t.Parallel()

	newProject := func(t *testing.T) *harness.Runner {
		t.Helper()
		dagu := harness.NewRunner(t)
		dagu.WriteFile("ci/release.yaml", "steps:\n  - id: deploy\n    run: ./deploy.sh\n")
		dagu.WriteFile("ci/release.test.yaml", "default_mock: {}\ncases:\n  - name: deploys\n    expect:\n      status: succeeded\n")
		dagu.WriteFile("ci/report.yaml", "steps:\n  - id: report\n    run: ./report.sh\n")
		dagu.WriteFile("ci/sync.yaml", "steps:\n  - id: sync\n    run: ./sync.sh\n    retry_polcy:\n      limit: 3\n")
		return dagu
	}

	t.Run("text", func(t *testing.T) {
		t.Parallel()

		result := newProject(t).Run("test", "ci")
		result.ExpectExitCode(2)
		expectLines(t, result.Stdout(),
			"PASS   ci/release.test.yaml: deploys  ",
			"ERROR  ci/sync.yaml: DAG does not load\n       ",
			"retry_polcy",
			"Cases: 1 passed\nDAGs: 1 does not load, 1 has no tests\n",
		)
		result.ExpectStdoutNotContains("ci/report.yaml")
	})

	t.Run("json", func(t *testing.T) {
		t.Parallel()

		result := newProject(t).Run("test", "--format", "json", "ci")
		result.ExpectExitCode(2)
		report := decodeReport(t, result.Stdout())
		require.Len(t, report.Cases, 1)
		require.Len(t, report.InvalidFiles, 1)
		require.Equal(t, "ci/sync.yaml", report.InvalidFiles[0].File)
		require.Equal(t, []string{"ci/report.yaml"}, report.UntestedDAGs)
	})
}

// The DAG files of the DAGs directory are the ones DAG discovery finds with
// the configured dag_discovery settings, the DAGs the server loads. A
// Kubernetes manifest in a subdirectory is then checked only with recursive
// discovery on.
func TestWorkflowTestDiscoveredDAGs(t *testing.T) {
	t.Parallel()

	newProject := func(t *testing.T) *harness.Runner {
		t.Helper()
		dagu := harness.NewRunner(t)
		dagu.WriteFile("dags/deploy.yaml", "steps:\n  - id: deploy\n    run: ./deploy.sh\n")
		dagu.WriteFile("dags/k8s/deployment.yaml", "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: deploy\n")
		return dagu
	}

	t.Run("recursive off", func(t *testing.T) {
		t.Parallel()

		dagu := newProject(t)
		result := dagu.RunWithEnv([]string{"DAGU_DAGS_DIR=" + dagu.ProjectPath("dags")}, "test")
		result.ExpectExitCode(0)
		result.ExpectStdout("Cases: 0 passed\nDAGs: 1 has no tests\n")
	})

	// A child DAG that a DAG calls is checked although discovery leaves out
	// its directory, since the run of the caller loads it.
	t.Run("called child DAG", func(t *testing.T) {
		t.Parallel()

		dagu := newProject(t)
		dagu.WriteFile("dags/release.yaml", "steps:\n  - id: run_etl\n    action: dag.run\n    with:\n      dag: etl/daily\n")
		dagu.WriteFile("dags/etl/daily.yaml", "steps:\n  - id: load\n    run: ./load.sh\n    depends: [transform]\n")
		result := dagu.RunWithEnv([]string{"DAGU_DAGS_DIR=" + dagu.ProjectPath("dags")}, "test")
		result.ExpectExitCode(2)
		expectLines(t, result.Stdout(),
			"ERROR  dags/etl/daily.yaml: DAG does not load\n       ",
			"Cases: 0 passed\nDAGs: 1 does not load, 2 have no tests\n",
		)
	})

	t.Run("recursive on", func(t *testing.T) {
		t.Parallel()

		dagu := newProject(t)
		env := []string{"DAGU_DAGS_DIR=" + dagu.ProjectPath("dags"), "DAGU_DAG_DISCOVERY_RECURSIVE=true"}
		result := dagu.RunWithEnv(env, "test")
		result.ExpectExitCode(2)
		expectLines(t, result.Stdout(),
			"ERROR  dags/k8s/deployment.yaml: DAG does not load\n       ",
			"Cases: 0 passed\nDAGs: 1 does not load, 1 has no tests\n",
		)
	})
}

// A DAG file argument, or a DAG name resolved against the DAGs directory,
// runs the test files beside the DAG file, and a test file selected twice
// runs once. A DAG file without one exits with status 2 and names the
// command that writes one.
func TestWorkflowTestDAGArgument(t *testing.T) {
	t.Parallel()

	t.Run("DAG file", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		result := dagu.Run("test", "workflows/release.yaml", "workflows/release.test.yaml")
		result.ExpectExitCode(0)
		expectLines(t, result.Stdout(),
			"PASS   workflows/release.test.yaml: deploys the built image  ",
			"PASS   workflows/release.test.yaml: a failed build stops the deploy  ",
			"Cases: 2 passed\n",
		)
	})

	t.Run("DAG name", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		env := []string{"DAGU_DAGS_DIR=" + dagu.ProjectPath("workflows")}
		result := dagu.RunWithEnv(env, "test", "--run", "deploys", "release")
		result.ExpectExitCode(0)
		expectLines(t, result.Stdout(),
			"PASS   workflows/release.test.yaml: deploys the built image  ",
			"Cases: 1 passed\n",
		)
	})

	t.Run("no test file", func(t *testing.T) {
		t.Parallel()

		dagu := harness.NewRunner(t)
		require.NoError(t, os.Remove(dagu.ProjectPath("workflows/release.test.yaml")))
		result := dagu.Run("test", "workflows/release.yaml")
		result.ExpectExitCode(2)
		result.ExpectStdout("")
		result.ExpectStderrContains("workflows/release.yaml has no test file; write one with: dagu test --init workflows/release.yaml")
	})
}

func TestWorkflowTestTimeout(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("test", "--timeout", "1s", "workflows/slow.test.yaml")
	result.ExpectExitCode(1)
	expectLines(t, result.Stdout(),
		"FAIL   workflows/slow.test.yaml: a real step outlasts the timeout  ",
		"       Did not finish within 1s.\n",
	)
	// The stop is logged in the case's log, not in the report.
	result.ExpectStderr("")
}

// An interrupted dagu test stops the running case, removes its case
// directory, starts no further case, and exits with a non-zero status.
func TestWorkflowTestInterrupt(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the harness stops a process with a signal that Windows does not deliver")
	}
	t.Parallel()

	dagu := harness.NewRunner(t)
	dagu.Mkdir("tmp")
	tmp := dagu.ProjectPath("tmp")
	process := dagu.StartWithEnv([]string{"TMPDIR=" + tmp, "TMP=" + tmp, "TEMP=" + tmp},
		"test", "workflows/slow.test.yaml", "workflows/uploader.test.yaml")
	// The case of slow.test.yaml runs a real step for 10 seconds once its
	// case directory exists.
	require.Eventually(t, func() bool {
		entries, err := os.ReadDir(tmp)
		return err == nil && len(entries) > 0
	}, harness.WaitTimeout(t), 50*time.Millisecond)

	process.Stop()

	require.NotZero(t, process.ExitCode())
	entries, err := os.ReadDir(tmp)
	require.NoError(t, err)
	require.Empty(t, entries)
	require.NotContains(t, process.Output(), "uploader")
}

// Invalid arguments exit with status 2 and run no case.
func TestWorkflowTestArguments(t *testing.T) {
	t.Parallel()

	for name, args := range map[string][]string{
		"missing path":     {"workflows/missing.test.yaml"},
		"unknown DAG name": {"missing"},
		"not a test file":  {"workflows/notes.txt"},
		"zero timeout":     {"--timeout", "0s", "workflows/release.test.yaml"},
		"invalid timeout":  {"--timeout", "soon", "workflows/release.test.yaml"},
		"unknown flag":     {"--no-such-flag", "workflows/release.test.yaml"},
		"invalid run":      {"--run", "(", "workflows/release.test.yaml"},
		"unknown format":   {"--format", "yaml", "workflows/release.test.yaml"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			// notes.txt is neither a test file nor a DAG file.
			dagu.WriteFile("workflows/notes.txt", "")
			result := dagu.Run(append([]string{"test"}, args...)...)
			result.ExpectExitCode(2)
			result.ExpectStderrNotEmpty()
			result.ExpectStdout("")
		})
	}
}

// expectLines fails unless out holds each part, each after the one before.
func expectLines(t *testing.T, out string, parts ...string) {
	t.Helper()

	rest := out
	for _, part := range parts {
		i := strings.Index(rest, part)
		require.GreaterOrEqual(t, i, 0, "missing %q after the earlier lines in:\n%s", part, out)
		rest = rest[i+len(part):]
	}
}

// pastedBlock returns the lines indented by nine spaces that follow title
// in out, without that indent.
func pastedBlock(t *testing.T, out, title string) string {
	t.Helper()

	_, rest, ok := strings.Cut(out, title)
	require.True(t, ok, "missing %q in:\n%s", title, out)
	var block strings.Builder
	for line := range strings.Lines(rest) {
		text, ok := strings.CutPrefix(line, "         ")
		if !ok {
			break
		}
		block.WriteString(text)
	}
	return block.String()
}

// snapshot maps each file under root to its content, and each directory to
// "dir".
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()

	files := make(map[string]string)
	require.NoError(t, filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			files[path] = "dir"
			return err
		}
		data, err := os.ReadFile(path) // #nosec G304 -- the path is under the test's project.
		files[path] = string(data)
		return err
	}))
	return files
}
