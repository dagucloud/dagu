// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagtest"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ansiSequence matches the escape sequences of a colored report.
var ansiSequence = regexp.MustCompile("\x1b\\[[0-9;]*m")

// With color on, the verbose text report styles each element, and without
// its escape sequences it is the plain report. Each line under a case or
// file aligns with the file, every line of a message that spans lines gets
// that indent, and error lines and a kept host value stay in the default
// color.
func TestTextReportColor(t *testing.T) {
	t.Parallel()

	write := func(color palette) string {
		var out bytes.Buffer
		report := &testReport{out: &out, color: color, verbose: true}
		report.writeCase(caseResult{
			file: "release.test.yaml", name: "deploys", duration: 80 * time.Millisecond,
			defaultMocked: []string{"build"},
			autoApproved:  []string{"gate"},
			notifications: []testNotification{{Kind: "mail_on.success", To: []string{"ops@example.com"}}},
			caseDir:       "/tmp/case",
			update: &caseUpdate{outcome: updateUpdated, kept: []keptValue{
				{step: "deploy", field: failureCallEnvPrefix + "HOME", vars: []string{"HOME"}},
			}},
		})
		report.writeCase(caseResult{
			file: "release.test.yaml", name: "stops", duration: 61 * time.Millisecond,
			failures: []caseFailure{{step: "deploy", field: failureStatus, expected: "skipped", actual: "aborted"}},
		})
		report.writeCase(caseResult{
			file: "ship.test.yaml", name: "ships",
			errors:  []dagtest.Finding{{Source: "secret TOKEN", Message: `Secret "TOKEN" needs a test value because a step runs for real.`}},
			fix:     "mocks:\n  deploy: {}\n",
			fileFix: "secrets:\n  - name: TOKEN\n",
		})
		report.writeInvalidTestFile("bad.test.yaml", []dagtest.Finding{{Source: "cases[0].mock", Message: "Unknown field cases[0].mock."}})
		report.writeUnloadedDAG("broken.yaml", []dagtest.Finding{{Message: "decoding failed:\n\n'spec.step' has invalid keys: typo"}})
		report.addUntestedDAG("notes.yaml")
		require.NoError(t, report.writeSummary())
		return out.String()
	}

	colored := write(palette{on: true})
	assert.Equal(t, "\x1b[1;32mPASS\x1b[0m   release.test.yaml: deploys  \x1b[2m0.08s\x1b[0m\n"+
		"       \x1b[2mDefault mock: build.\x1b[0m\n"+
		"       \x1b[2mApproved automatically: gate.\x1b[0m\n"+
		"       \x1b[2mWould send mail_on.success to ops@example.com.\x1b[0m\n"+
		"       \x1b[2mKept the case directory \"/tmp/case\".\x1b[0m\n"+
		"       Step \"deploy\" variable \"HOME\" kept as written because it holds the value of host variable HOME.\n"+
		"       \x1b[2mExpect updated.\x1b[0m\n"+
		"\x1b[1;31mFAIL\x1b[0m   release.test.yaml: stops  \x1b[2m0.06s\x1b[0m\n"+
		"       \x1b[31mStep \"deploy\": expected status skipped, got aborted.\x1b[0m\n"+
		"\x1b[1;31mERROR\x1b[0m  ship.test.yaml: ships\n"+
		"       Secret \"TOKEN\" needs a test value because a step runs for real.\n"+
		"       \x1b[36mAdd this to the case:\x1b[0m\n"+
		"         \x1b[36mmocks:\x1b[0m\n"+
		"         \x1b[36m  deploy: {}\x1b[0m\n"+
		"       \x1b[36mAdd this to the test file:\x1b[0m\n"+
		"         \x1b[36msecrets:\x1b[0m\n"+
		"         \x1b[36m  - name: TOKEN\x1b[0m\n"+
		"\x1b[1;31mERROR\x1b[0m  bad.test.yaml: test file is invalid\n"+
		"       Unknown field cases[0].mock.\n"+
		"\x1b[1;31mERROR\x1b[0m  broken.yaml: DAG does not load\n"+
		"       decoding failed:\n"+
		"       'spec.step' has invalid keys: typo\n"+
		"\n"+
		"Cases: \x1b[1;32m1\x1b[0m passed, \x1b[1;31m1\x1b[0m failed, \x1b[1;31m1\x1b[0m error\n"+
		"Test files: \x1b[1;31m1\x1b[0m is invalid\n"+
		"DAGs: \x1b[1;31m1\x1b[0m does not load, \x1b[1m1\x1b[0m has no tests\n", colored)
	assert.Equal(t, write(palette{}), ansiSequence.ReplaceAllString(colored, ""))
}

// Without -v, a case leaves out the default mock, the automatic approvals,
// and the notifications, and keeps its case directory and update lines.
func TestTextReportVerbose(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	report := &testReport{out: &out}
	report.writeCase(caseResult{
		file: "release.test.yaml", name: "deploys", duration: 80 * time.Millisecond,
		defaultMocked: []string{"build"},
		autoApproved:  []string{"gate"},
		notifications: []testNotification{{Kind: "mail_on_error", Step: "deploy", To: []string{"ops@example.com"}}},
		caseDir:       "/tmp/case",
		update:        &caseUpdate{outcome: updateKept, reason: keptUnfinished},
	})
	assert.Equal(t, "PASS   release.test.yaml: deploys  0.08s\n"+
		"       Kept the case directory \"/tmp/case\".\n"+
		"       Expect kept because the run did not finish.\n", out.String())
}

// The summary leaves out each count of zero but the passed one, and each
// count is bold, and colored by its outcome unless it is zero.
func TestTextReportSummary(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		report testReport
		want   string
	}{
		{"Nothing", testReport{}, "Cases: \x1b[1m0\x1b[0m passed\n"},
		{"Passed", testReport{passed: 2, wrote: true}, "\nCases: \x1b[1;32m2\x1b[0m passed\n"},
		{"Errors", testReport{failed: 1, invalid: 2, wrote: true},
			"\nCases: \x1b[1m0\x1b[0m passed, \x1b[1;31m1\x1b[0m failed, \x1b[1;31m2\x1b[0m errors\n"},
		{"Files", testReport{passed: 1, invalidTestFiles: 2, unloadedDAGs: 2, untestedDAGs: 1, wrote: true},
			"\nCases: \x1b[1;32m1\x1b[0m passed\nTest files: \x1b[1;31m2\x1b[0m are invalid\n" +
				"DAGs: \x1b[1;31m2\x1b[0m do not load, \x1b[1m1\x1b[0m has no tests\n"},
	} {
		var out bytes.Buffer
		report := tc.report
		report.out, report.color = &out, palette{on: true}
		require.NoError(t, report.writeSummary(), tc.name)
		assert.Equal(t, tc.want, out.String(), tc.name)
	}
}

// A failure reads as a sentence that names the run or the step.
func TestCaseFailureString(t *testing.T) {
	t.Parallel()

	runText := func(text string) json.RawMessage { return json.RawMessage(quoteJSON(text)) }
	for _, tc := range []struct {
		failure caseFailure
		want    string
	}{
		{caseFailure{field: failureStatus, expected: "succeeded", actual: "failed"}, "Run: expected status succeeded, got failed."},
		{caseFailure{step: "fetch", field: failureAttempts, expected: 3, actual: 4}, `Step "fetch": expected 3 attempts, got 4.`},
		{caseFailure{step: "fetch", field: failureAttempts, expected: 1, actual: 2}, `Step "fetch": expected 1 attempt, got 2.`},
		{caseFailure{step: "count", field: failureOutputPrefix + "files", expected: runText("3"), actual: runText("2")},
			`Step "count": output "files" is "2", expected "3".`},
		{caseFailure{step: "summary", field: "stdout" + failureContains, expected: "3 files changed"},
			`Step "summary": stdout does not contain "3 files changed".`},
		{caseFailure{step: "deploy", field: failureCallRun, expected: runText(`./deploy.sh "v1.2.3"`), actual: runText(`./deploy.sh "v1.2.4"`)},
			`Step "deploy": called with ./deploy.sh "v1.2.4", expected ./deploy.sh "v1.2.3".`},
		{caseFailure{step: "post", field: failureCallInputPrefix + "url", expected: runText("https://b")},
			`Step "post": input "url" is not set, expected "https://b".`},
		{caseFailure{field: failureTimeout, expected: 5 * time.Minute}, "Did not finish within 5m."},
		{caseFailure{field: failureError, actual: `step "ask" waits for input that a test cannot give`},
			`Step "ask" waits for input that a test cannot give.`},
	} {
		assert.Equal(t, tc.want, tc.failure.String())
	}
}

// Color is on when FORCE_COLOR or CLICOLOR_FORCE asks for it, also under
// TERM=dumb, and off for output that is not a terminal, under NO_COLOR
// whatever else is set, and with only CI variables set. The JSON and JUnit
// reports are the same with color forced. The test sets environment
// variables, so it does not run in parallel.
func TestTestColor(t *testing.T) {
	home := writeInitDAG(t, "ship.yaml", "steps:\n  - id: deploy\n    run: ./deploy.sh\n")
	writeTestFile(t, filepath.Join(home, "dags", "ship.test.yaml"), passingCase("ships"))

	// run returns the stdout of dagu test with args under env. The case is
	// invalid, since its step is not mocked, so every run reports the same.
	run := func(env map[string]string, args ...string) string {
		for _, name := range []string{"NO_COLOR", "FORCE_COLOR", "CLICOLOR_FORCE", "TERM"} {
			t.Setenv(name, env[name])
		}
		for _, name := range []string{"CI", "GITHUB_ACTIONS"} {
			if value, ok := env[name]; ok {
				t.Setenv(name, value)
			}
		}
		stdout, err := runTestCommand(t, home, append(args, "ship")...)
		var exit *exitStatusError
		require.ErrorAs(t, err, &exit)
		require.Equal(t, testExitInvalid, exit.code)
		return stdout
	}
	plain := run(nil)
	require.Contains(t, plain, "ERROR  ")
	require.NotContains(t, plain, "\x1b")

	for _, tc := range []struct {
		name    string
		env     map[string]string
		colored bool
	}{
		{"CI", map[string]string{"CI": "true", "GITHUB_ACTIONS": "true"}, false},
		{"ForceColor", map[string]string{"FORCE_COLOR": "1"}, true},
		{"ForceColorZero", map[string]string{"FORCE_COLOR": "0"}, false},
		{"ForceColorFalse", map[string]string{"FORCE_COLOR": "false"}, false},
		{"CLIColorForce", map[string]string{"CLICOLOR_FORCE": "1"}, true},
		{"NoColorWins", map[string]string{"NO_COLOR": "1", "FORCE_COLOR": "1", "CLICOLOR_FORCE": "1"}, false},
		{"ForceColorDumbTerminal", map[string]string{"TERM": "dumb", "FORCE_COLOR": "1"}, true},
	} {
		stdout := run(tc.env)
		if !tc.colored {
			assert.Equal(t, plain, stdout, tc.name)
			continue
		}
		assert.Contains(t, stdout, "\x1b[1;31mERROR\x1b[0m  ", tc.name)
		assert.Equal(t, plain, ansiSequence.ReplaceAllString(stdout, ""), tc.name)
	}

	for _, format := range []string{"json", "junit"} {
		want := run(nil, "--format", format)
		assert.Equal(t, want, run(map[string]string{"FORCE_COLOR": "1"}, "--format", format), format)
	}
}

// An error of dagu validate that spans lines keeps its later lines under the
// file, without blank lines, and each error of a file has a line of its own.
func TestValidateReportLayout(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	report := &validateReport{out: &out, warned: map[string]struct{}{}}
	report.writeError("a.yaml", newValidationFailure("a.yaml", ir.ErrorList{
		errors.New("decoding failed:\n\n'x' has invalid keys: y"),
		errors.New("entrypoint document must not define name"),
	}))
	report.writeWarning("b.yaml", "library DAGs are not scheduled")
	report.writeSummary(2, 1)
	assert.Equal(t, "ERROR  a.yaml: decoding failed:\n"+
		"       'x' has invalid keys: y\n"+
		"ERROR  a.yaml: entrypoint document must not define name\n"+
		"WARN   b.yaml: Library DAGs are not scheduled.\n"+
		"\n"+
		"DAGs: 1 valid, 1 invalid, 1 with warnings\n", out.String())
}
