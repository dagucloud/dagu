// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/dagtest"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime/agent"
	"github.com/dagucloud/dagu/v3/internal/runtime/stepmock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The facts of a run count the executions of every run attempt, list every
// step in DAG order and then every handler in Spec 101's order, including
// ones that never started, and pass check. The first attempt fails sync,
// and the run's retry policy retries it.
func TestExpectFromRun(t *testing.T) {
	t.Parallel()

	tc, status, err := runCase(t, `
retry_policy:
  limit: 2
  interval_sec: 3600
mail_on:
  success: true
info_mail:
  from: dagu@example.com
  to: ops@example.com
handler_on:
  exit:
    run: echo exit
  failure:
    run: echo failure
steps:
  - name: sync data
    id: sync
    run: ./sync.sh
  - name: report
    depends: sync
    run: echo report
`, caseOptions{mocks: map[string]stepmock.Step{"sync data": {Results: []stepmock.Result{{ExitCode: 1}, {}}}}})
	require.NoError(t, err)

	expect := tc.expectFromRun(status)
	assert.Equal(t, dagtest.Expect{
		Status:   "succeeded",
		Attempts: new(2),
		Steps: []dagtest.StepExpect{
			{Key: "sync", Step: "sync data", Status: "succeeded", Attempts: new(2)},
			{Key: "report", Step: "report", Status: "succeeded", Attempts: new(1)},
			{Key: "handler_on.failure", Handler: ir.HandlerOnFailure, Status: "not_started", Attempts: new(0)},
			{Key: "handler_on.exit", Handler: ir.HandlerOnExit, Status: "succeeded", Attempts: new(2)},
		},
		Notifications: []dagtest.Notification{{Kind: "mail_on.success", To: []string{"ops@example.com"}}},
	}, expect)
	assert.Empty(t, tc.check(expect, status))
}

// A handler run again by its retry_policy counts each execution of its
// action; one that never started counts none.
func TestExpectHandlerRetries(t *testing.T) {
	t.Parallel()

	tc, status, err := runCase(t, `
handler_on:
  exit:
    run: ./notify.sh
    retry_policy: {limit: 3, interval_sec: 3600}
  failure:
    run: ./page.sh
steps:
  - run: "true"
`, caseOptions{handlers: map[ir.HandlerType]stepmock.Step{
		ir.HandlerOnExit: {Results: []stepmock.Result{{ExitCode: 1}, {ExitCode: 1}, {}}},
	}})
	require.NoError(t, err)

	expect := tc.expectFromRun(status)
	steps := expect.Steps[len(expect.Steps)-2:]
	assert.Equal(t, []dagtest.StepExpect{
		{Key: "handler_on.failure", Handler: ir.HandlerOnFailure, Status: "not_started", Attempts: new(0)},
		{Key: "handler_on.exit", Handler: ir.HandlerOnExit, Status: "succeeded", Attempts: new(3)},
	}, steps)
	assert.Empty(t, tc.check(expect, status))
}

// A text output matches a string exactly and any other value by the JSON
// rule against its text; a type: json output always matches by the JSON
// rule, which ignores unlisted keys and compares arrays and numbers by
// value.
func TestCheckOutputs(t *testing.T) {
	t.Parallel()

	published := `{"files":"3","stats":"{\"files\":3,\"lines\":40,\"tags\":[\"a\",\"b\"]}","ratio":1.50,"note":"not json"}`
	status := &ir.DAGRunStatus{Status: ir.Succeeded, Nodes: []*ir.Node{{
		Step:             ir.Step{Name: "count"},
		Status:           ir.NodeSucceeded,
		DoneCount:        1,
		StepOutputsValue: &published,
	}}}
	tc := &testCase{ended: []*ir.DAGRunStatus{status}}
	stats := `{"files":3,"lines":40,"tags":["a","b"]}`

	for _, tt := range []struct {
		name   string
		output dagtest.OutputExpect
		// failure is the report line, or empty when the output matches.
		failure string
	}{
		{"TextExact", dagtest.OutputExpect{Name: "files", Value: "3"}, ""},
		{"TextDiffers", dagtest.OutputExpect{Name: "files", Value: "03"}, `Step "count": output "files" is "3", expected "03".`},
		{"TextAsJSON", dagtest.OutputExpect{Name: "files", Value: 3}, ""},
		{"Subset", dagtest.OutputExpect{Name: "stats", Value: map[string]any{"files": 3}, JSON: true}, ""},
		{"SubsetDiffers", dagtest.OutputExpect{Name: "stats", Value: map[string]any{"lines": 41}, JSON: true},
			`Step "count": output "stats" is ` + stats + `, expected {"lines":41}.`},
		{"ArrayExact", dagtest.OutputExpect{Name: "stats", Value: map[string]any{"tags": []any{"a"}}, JSON: true},
			`Step "count": output "stats" is ` + stats + `, expected {"tags":["a"]}.`},
		{"NumberByValue", dagtest.OutputExpect{Name: "ratio", Value: 1.5}, ""},
		{"TextNotJSON", dagtest.OutputExpect{Name: "note", Value: map[string]any{"a": 1}},
			`Step "count": output "note" is "not json", expected {"a":1}.`},
		{"NotPublished", dagtest.OutputExpect{Name: "missing", Value: "x"}, `Step "count": output "missing" is not set, expected "x".`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			failures := tc.check(dagtest.Expect{Steps: []dagtest.StepExpect{
				{Key: "count", Step: "count", Outputs: []dagtest.OutputExpect{tt.output}},
			}}, status)
			if tt.failure == "" {
				assert.Empty(t, failures)
				return
			}
			assert.Equal(t, []string{tt.failure}, failureLines(failures))
		})
	}
}

// Notifications pair without regard to order. An item without step or to
// may take any notification of its kind, so a stricter item still finds
// its own.
func TestCheckNotifications(t *testing.T) {
	t.Parallel()

	dag := &ir.DAG{Steps: []ir.Step{{Name: "load data", ID: "load"}}}
	failure := agent.Notification{Kind: agent.NotificationMailOnFailure, To: []string{"a@example.com", "b@example.com"}}
	stepError := agent.Notification{Kind: agent.NotificationMailOnError, Step: "load data", To: []string{"a@example.com"}}
	sentLine := `mail_on_error of step "load" to a@example.com; mail_on.failure to a@example.com, b@example.com`

	for _, tt := range []struct {
		name     string
		sent     []agent.Notification
		expected []dagtest.Notification
		// failure is the report line, or empty when the list holds.
		failure string
	}{
		{"AnyOrder", []agent.Notification{stepError, failure}, []dagtest.Notification{
			{Kind: "mail_on.failure", To: []string{"b@example.com", "a@example.com"}},
			{Kind: "mail_on_error", Step: "load data"},
		}, ""},
		{"LooseItemFirst", []agent.Notification{
			{Kind: agent.NotificationMailOnFailure, To: []string{"a@example.com"}},
			{Kind: agent.NotificationMailOnFailure, To: []string{"b@example.com"}},
		}, []dagtest.Notification{
			{Kind: "mail_on.failure"},
			{Kind: "mail_on.failure", To: []string{"a@example.com"}},
		}, ""},
		{"None", []agent.Notification{stepError, failure}, []dagtest.Notification{},
			"Notifications: expected none, got " + sentLine + "."},
		{"OtherRecipients", []agent.Notification{stepError, failure}, []dagtest.Notification{
			{Kind: "mail_on_error", Step: "load data"},
			{Kind: "mail_on.failure", To: []string{"a@example.com"}},
		}, `Notifications: expected mail_on_error of step "load"; mail_on.failure to a@example.com, got ` + sentLine + "."},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tc := &testCase{dag: dag, notifications: tt.sent}
			failures := tc.check(dagtest.Expect{Notifications: tt.expected}, &ir.DAGRunStatus{Status: ir.Failed})
			if tt.failure == "" {
				assert.Empty(t, failures)
				return
			}
			assert.Equal(t, []string{tt.failure}, failureLines(failures))
		})
	}
}

// A report masks the test values of secrets wherever a failure shows them:
// in the expected text of a log or an output, and in the recipients of a mail,
// which the case also lists when it passes.
func TestReportMasksSecrets(t *testing.T) {
	t.Parallel()

	const secret = "ops-1f9c@example.invalid"
	home := writeInitDAG(t, "alert.yaml", `secrets:
  - name: OPS_MAILBOX
    provider: env
    key: DAGU_TEST_UNSET_OPS_MAILBOX
smtp:
  host: smtp.example.invalid
  port: "587"
error_mail:
  from: dagu@example.invalid
  to: ${OPS_MAILBOX}
mail_on:
  failure: true
steps:
  - id: check
    run: exit 1
    outputs:
      - name: owner
`)
	testPath := filepath.Join(home, "dags", "alert.test.yaml")
	require.NoError(t, os.WriteFile(testPath, []byte(`secrets:
  OPS_MAILBOX: `+secret+`
mocks:
  check:
    exit_code: 1
cases:
  - name: every value is wrong
    expect:
      steps:
        check:
          stdout:
            contains: mail to `+secret+`
            matches: ^`+regexp.QuoteMeta(secret)+`$
          called_with:
            run:
              matches: ^`+regexp.QuoteMeta(secret)+`$
          outputs:
            owner: owned by `+secret+`
      notifications:
        - kind: mail_on.failure
          to: [`+secret+`, other@example.invalid]
  - name: the mail is right
    expect:
      status: failed
`), 0o600))

	for _, args := range [][]string{{"--verbose"}, {"--format", "json"}, {"--format", "junit"}} {
		stdout, err := runTestCommand(t, home, append(args, testPath)...)
		var exit *exitStatusError
		require.ErrorAs(t, err, &exit)
		assert.Equal(t, testExitFailed, exit.code)
		// JSON writes the backslashes of the quoted form twice.
		assert.NotContains(t, strings.ReplaceAll(stdout, `\`, ""), secret)
		assert.Contains(t, stdout, "other@example.invalid")
	}

	stdout, _ := runTestCommand(t, home, "--verbose", testPath)
	assertInOrder(t, stdout,
		`       Step "check": output "owner" is not set, expected "owned by *******".`+"\n",
		`       Step "check": stdout does not contain "mail to *******".`+"\n",
		`       Step "check": stdout does not match "^*******$".`+"\n",
		`       Step "check": called with exit 1, expected it to match "^*******$".`+"\n",
		"       Notifications: expected mail_on.failure to *******, other@example.invalid, got mail_on.failure to *******.\n",
		"PASS   "+testReportPath(testPath)+": the mail is right  ",
		"       Would send mail_on.failure to *******.\n")
}

// calledWithDAG passes an upstream output, an env entry, and a secret into a
// command step and an action step. Its failure handler never runs in a run
// that succeeds.
const calledWithDAG = `secrets:
  - name: API_TOKEN
    provider: env
    key: DAGU_TEST_UNSET_CALLED_WITH_TOKEN
env:
  - REGION: eu-west-1
steps:
  - id: build
    run: ./build.sh
    outputs:
      - name: image_tag
  - id: deploy
    depends: build
    run: ./deploy.sh "${steps.build.outputs.image_tag}"
    env:
      - IMAGE_TAG: ${steps.build.outputs.image_tag}
  - id: notify
    depends: deploy
    action: http.request
    with:
      method: POST
      url: https://hooks.example.invalid/deploys
      headers:
        Authorization: Bearer ${API_TOKEN}
      body: deployed ${steps.build.outputs.image_tag}
handler_on:
  failure:
    run: ./rollback.sh
`

// calledWithMocks handle every source of calledWithDAG.
const calledWithMocks = `mocks:
  build:
    outputs:
      image_tag: v1.2.3
  deploy: {}
  notify: {}
  handler_on.failure: {}
`

// called_with checks what each mocked step would have been called with:
// the run text with the upstream output in it, the listed with inputs only,
// and the listed variables, a secret as its placeholder. Each mismatch is
// reported with its actual value, the secret masked, and a step that never
// ran fails its assertion.
func TestCheckCalledWith(t *testing.T) {
	t.Parallel()

	home := writeInitDAG(t, "release.yaml", calledWithDAG)
	testPath := filepath.Join(home, "dags", "release.test.yaml")
	require.NoError(t, os.WriteFile(testPath, []byte(calledWithMocks+`cases:
  - name: deploy takes the built tag
    expect:
      steps:
        deploy:
          called_with:
            run: ./deploy.sh "v1.2.3"
            env:
              IMAGE_TAG: v1.2.3
              REGION: eu-west-1
        notify:
          called_with:
            with:
              method: POST
              headers:
                Authorization: Bearer <secret:API_TOKEN>
  - name: the run contains and matches the tag
    expect:
      steps:
        deploy:
          called_with:
            run:
              contains: v1.2.3
              matches: 'deploy\.sh "v\d+\.\d+\.\d+"$'
  - name: every mismatch is reported
    mocks:
      build:
        outputs:
          image_tag: v1.2.4
    expect:
      steps:
        deploy:
          called_with:
            run:
              contains: v1.2.3
            env:
              IMAGE_TAG: v1.2.3
              DAGU_TEST_UNSET_CALLED_WITH_VAR: x
        notify:
          called_with:
            with:
              body: deployed v1.2.3
              headers:
                Authorization: Bearer other
              timeout: 30
        handler_on.failure:
          called_with:
            run: ./rollback.sh
`), 0o600))

	reported := testReportPath(testPath)
	stdout, err := runTestCommand(t, home, testPath)
	var exit *exitStatusError
	require.ErrorAs(t, err, &exit)
	assert.Equal(t, testExitFailed, exit.code)
	assertInOrder(t, stdout,
		"PASS   "+reported+": deploy takes the built tag  ",
		"PASS   "+reported+": the run contains and matches the tag  ",
		"FAIL   "+reported+": every mismatch is reported  ",
		`       Step "deploy": called with ./deploy.sh "v1.2.4", expected it to contain "v1.2.3".`+"\n"+
			`       Step "deploy": variable "IMAGE_TAG" is "v1.2.4", expected "v1.2.3".`+"\n"+
			`       Step "deploy": variable "DAGU_TEST_UNSET_CALLED_WITH_VAR" is not set, expected "x".`+"\n"+
			`       Step "notify": input "body" is "deployed v1.2.4", expected "deployed v1.2.3".`+"\n"+
			`       Step "notify": input "headers" is {"Authorization":"Bearer *******"}, expected {"Authorization":"Bearer other"}.`+"\n"+
			`       Step "notify": input "timeout" is not set, expected 30.`+"\n"+
			`       Step "handler_on.failure": expected a call, got none.`+"\n",
		"Cases: 2 passed, 1 failed\n")

	stdout, err = runTestCommand(t, home, "--format", "json", "--run", "every mismatch", testPath)
	require.ErrorAs(t, err, &exit)
	var report struct {
		Cases []struct {
			Failures []map[string]any `json:"failures"`
		} `json:"cases"`
	}
	require.NoError(t, json.Unmarshal([]byte(stdout), &report))
	require.Len(t, report.Cases, 1)
	failures := report.Cases[0].Failures
	require.Len(t, failures, 7)
	assert.Equal(t, map[string]any{
		"step": "deploy", "field": "called_with.run.contains", "expected": "v1.2.3", "actual": `./deploy.sh "v1.2.4"`,
	}, failures[0])
	assert.Equal(t, map[string]any{
		"step": "notify", "field": "called_with.with.headers",
		"expected": map[string]any{"Authorization": "Bearer other"},
		"actual":   map[string]any{"Authorization": "Bearer *******"},
	}, failures[4])
	assert.Equal(t, map[string]any{"step": "notify", "field": "called_with.with.timeout", "expected": float64(30)}, failures[5])
	assert.Equal(t, map[string]any{"step": "handler_on.failure", "field": "called_with"}, failures[6])
}

// A real step is checked against what it ran with, as a mocked one is.
func TestCheckCalledWithRealStep(t *testing.T) {
	t.Parallel()

	home := writeInitDAG(t, "greet.yaml", `params:
  - name: who
    default: world
steps:
  - id: greet
    run: echo "hello ${params.who}"
    env:
      - GREETING: hello
`)
	testPath := filepath.Join(home, "dags", "greet.test.yaml")
	require.NoError(t, os.WriteFile(testPath, []byte(`real: [greet]
cases:
  - name: greets the param
    params:
      who: dagu
    expect:
      steps:
        greet:
          status: succeeded
          called_with:
            run: echo "hello dagu"
            env:
              GREETING: hello
`), 0o600))

	stdout, err := runTestCommand(t, home, testPath)
	require.NoError(t, err, stdout)
	assert.Contains(t, stdout, "PASS   "+testReportPath(testPath)+": greets the param  ")
}
