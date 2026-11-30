// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/dagtest"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ansiSequence matches the escape sequences of a colored report.
var ansiSequence = regexp.MustCompile("\x1b\\[[0-9;]*m")

// With color on, the text report styles each element, and without its
// escape sequences it is the plain report. Error lines and a kept host value
// stay in the default color, and every line of a message that spans lines
// gets the indent of its first line.
func TestTextReportColor(t *testing.T) {
	t.Parallel()

	write := func(color palette) string {
		var out bytes.Buffer
		report := &testReport{out: &out, color: color}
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
			errors:  []dagtest.Finding{{Source: "secret TOKEN", Message: "has no value"}},
			fix:     "mocks:\n  deploy: {}\n",
			fileFix: "secrets:\n  - name: TOKEN\n",
		})
		report.writeInvalidFile("broken.yaml", []dagtest.Finding{
			{Message: "the DAG fails to load: decoding failed:\n\n'spec.step' has invalid keys: typo"},
		})
		report.addUntestedDAG("notes.yaml")
		require.NoError(t, report.writeSummary())
		return out.String()
	}

	colored := write(palette{on: true})
	assert.Equal(t, "\x1b[1;32mPASS\x1b[0m release.test.yaml: deploys \x1b[2m(0.08s)\x1b[0m\n"+
		"  \x1b[2mdefault mock: build\x1b[0m\n"+
		"  \x1b[2mapproved automatically: gate\x1b[0m\n"+
		"  \x1b[2mnotification mail_on.success: ops@example.com\x1b[0m\n"+
		"  \x1b[2mcase directory /tmp/case\x1b[0m\n"+
		"  step deploy called_with.env.HOME: kept, it holds the value of host variable HOME\n"+
		"  \x1b[2mexpect updated\x1b[0m\n"+
		"\x1b[1;31mFAIL\x1b[0m release.test.yaml: stops \x1b[2m(0.06s)\x1b[0m\n"+
		"  \x1b[31mstep deploy: expected skipped, got aborted\x1b[0m\n"+
		"\x1b[1;33mINVALID\x1b[0m ship.test.yaml: ships\n"+
		"  secret TOKEN: has no value\n"+
		"  \x1b[36mfix, ready to paste:\x1b[0m\n"+
		"    \x1b[36mmocks:\x1b[0m\n"+
		"    \x1b[36m  deploy: {}\x1b[0m\n"+
		"  \x1b[36mfix for the test file, ready to paste:\x1b[0m\n"+
		"    \x1b[36msecrets:\x1b[0m\n"+
		"    \x1b[36m  - name: TOKEN\x1b[0m\n"+
		"\x1b[1;33mINVALID\x1b[0m broken.yaml\n"+
		"  the DAG fails to load: decoding failed:\n"+
		"  'spec.step' has invalid keys: typo\n"+
		"\x1b[1m3\x1b[0m cases: \x1b[1;32m1\x1b[0m passed, \x1b[1;31m1\x1b[0m failed, \x1b[1;33m1\x1b[0m invalid, "+
		"\x1b[1;33m1\x1b[0m invalid file, \x1b[1m1\x1b[0m DAG without tests\n", colored)
	assert.Equal(t, write(palette{}), ansiSequence.ReplaceAllString(colored, ""))
}

// Each count of the summary is bold, and colored by its outcome unless it is
// zero, so a zero count draws no attention.
func TestTextReportSummaryColor(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		report testReport
		want   string
	}{
		{"Passed", testReport{passed: 2}, "\x1b[1m2\x1b[0m cases: \x1b[1;32m2\x1b[0m passed, \x1b[1m0\x1b[0m failed\n"},
		{"Failed", testReport{failed: 1}, "\x1b[1m1\x1b[0m case: \x1b[1m0\x1b[0m passed, \x1b[1;31m1\x1b[0m failed\n"},
	} {
		var out bytes.Buffer
		report := tc.report
		report.out, report.color = &out, palette{on: true}
		require.NoError(t, report.writeSummary(), tc.name)
		assert.Equal(t, tc.want, out.String(), tc.name)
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
	require.Contains(t, plain, "INVALID ")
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
		assert.Contains(t, stdout, "\x1b[1;33mINVALID\x1b[0m ", tc.name)
		assert.Equal(t, plain, ansiSequence.ReplaceAllString(stdout, ""), tc.name)
	}

	for _, format := range []string{"json", "junit"} {
		want := run(nil, "--format", format)
		assert.Equal(t, want, run(map[string]string{"FORCE_COLOR": "1"}, "--format", format), format)
	}
}
