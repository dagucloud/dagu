// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/stretchr/testify/require"
)

// loadPublishStep loads a DAG whose one step has the given extra lines.
func loadPublishStep(t *testing.T, fields string, opts ...LoadOption) (*ir.DAG, error) {
	t.Helper()
	return LoadYAML(context.Background(), []byte(`
steps:
  - id: publish
    run: ./publish.sh
    `+fields+`
`), opts...)
}

func TestWaitForBuilds(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		fields string
		want   ir.WaitFor
	}{
		{
			name:   "URL",
			fields: "wait_for: https://api.github.com",
			want:   ir.WaitFor{Conditions: []string{"https://api.github.com"}, OnTimeout: ir.WaitTimeoutFail},
		},
		{
			name:   "List",
			fields: "wait_for: [https://api.github.com, 'tcp://db.example.com:5432']",
			want: ir.WaitFor{
				Conditions: []string{"https://api.github.com", "tcp://db.example.com:5432"},
				OnTimeout:  ir.WaitTimeoutFail,
			},
		},
		{
			name:   "TimeoutAndSkip",
			fields: "wait_for: https://api.github.com\n    wait_timeout_sec: 60\n    on_wait_timeout: skip",
			want: ir.WaitFor{
				Conditions: []string{"https://api.github.com"},
				Timeout:    time.Minute,
				OnTimeout:  ir.WaitTimeoutSkip,
				TimeoutSet: true,
			},
		},
		{
			name:   "NoLimit",
			fields: "wait_for: https://api.github.com\n    wait_timeout_sec: 0",
			want:   ir.WaitFor{Conditions: []string{"https://api.github.com"}, OnTimeout: ir.WaitTimeoutFail, TimeoutSet: true},
		},
		{
			// The step waits in the run of each node.
			name:   "CommandStepWithNodes",
			fields: "wait_for: https://api.github.com\n    nodes: web",
			want:   ir.WaitFor{Conditions: []string{"https://api.github.com"}, OnTimeout: ir.WaitTimeoutFail},
		},
		{
			// The URL is checked once the reference resolves.
			name:   "Reference",
			fields: "wait_for: ${env.API_URL}",
			want:   ir.WaitFor{Conditions: []string{"${env.API_URL}"}, OnTimeout: ir.WaitTimeoutFail},
		},
		{
			name:   "Internet",
			fields: "wait_for: internet",
			want:   ir.WaitFor{Conditions: []string{"internet"}, OnTimeout: ir.WaitTimeoutFail},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := loadPublishStep(t, tt.fields)
			require.NoError(t, err)
			require.Equal(t, &tt.want, dag.Steps[0].WaitFor)
		})
	}
}

// A path counts as one on every system, also when it is written for Windows,
// so a DAG loads on Linux and runs on a Windows worker.
func TestWaitForPathBuilds(t *testing.T) {
	t.Parallel()

	for _, path := range []string{
		"/Volumes/nas/reports",
		"./ready",
		"../incoming/orders.done",
		"~/inbox",
		`C:\data\ready`,
		"C:/data/ready",
		`\\nas\reports`,
		`.\ready`,
		`..\incoming`,
		`~\inbox`,
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			dag, err := loadPublishStep(t, "wait_for: '"+path+"'")
			require.NoError(t, err)
			require.Equal(t, []string{path}, dag.Steps[0].WaitFor.Conditions)
		})
	}
}

// Each row of the table of errors in Spec 119 that a condition or none can
// reach.
func TestWaitForRejects(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		fields  string
		message string
	}{
		{
			name:    "Scheme",
			fields:  "wait_for: ftp://files.example.com",
			message: "field 'wait_for': must start with http://, https://, or tcp://",
		},
		{
			name:    "NoHost",
			fields:  "wait_for: https:///path",
			message: "field 'wait_for': has no host",
		},
		{
			name:    "Port",
			fields:  "wait_for: tcp://db.example.com:70000",
			message: "field 'wait_for': has a port outside 1 to 65535",
		},
		{
			name:    "TCPWithoutPort",
			fields:  "wait_for: tcp://db.example.com",
			message: "field 'wait_for': needs a port after tcp://",
		},
		{
			name:    "TCPWithPath",
			fields:  "wait_for: tcp://db.example.com:5432/orders",
			message: "field 'wait_for': has more than a host and a port after tcp://",
		},
		{
			name:    "EntryOfList",
			fields:  "wait_for: [https://api.github.com, ftp://files.example.com]",
			message: "field 'wait_for[1]': must start with",
		},
		{
			name:    "EntryNotText",
			fields:  "wait_for: [https://api.github.com, 5432]",
			message: "field 'wait_for[1]': must be a text or a list of texts",
		},
		{
			name:    "EmptyList",
			fields:  "wait_for: []",
			message: "field 'wait_for': names nothing to wait for; use none to turn off the default",
		},
		{
			name:    "NoneBesideOthers",
			fields:  "wait_for: [https://api.github.com, none]",
			message: "field 'wait_for[1]': cannot have none beside other conditions",
		},
		{
			// An object, such as one that holds the longest wait.
			name:    "Object",
			fields:  "wait_for: {url: 'https://api.github.com', timeout_sec: 60}",
			message: "field 'wait_for': must be a text or a list of texts; set the longest wait with wait_timeout_sec",
		},
		{
			name:    "NegativeTimeout",
			fields:  "wait_for: https://api.github.com\n    wait_timeout_sec: -1",
			message: "field 'wait_timeout_sec': must be a whole number of seconds, or 0 for no limit",
		},
		{
			name:    "FractionalTimeout",
			fields:  "wait_for: https://api.github.com\n    wait_timeout_sec: 1.5",
			message: "field 'wait_timeout_sec': must be a whole number of seconds, or 0 for no limit",
		},
		{
			name:    "OnWaitTimeout",
			fields:  "wait_for: https://api.github.com\n    wait_timeout_sec: 60\n    on_wait_timeout: retry",
			message: "field 'on_wait_timeout': must be fail or skip",
		},
		{
			name:    "TimeoutWithoutWaitFor",
			fields:  "wait_timeout_sec: 60",
			message: "field 'wait_timeout_sec': needs wait_for",
		},
		{
			name:    "OnWaitTimeoutWithNone",
			fields:  "wait_for: none\n    on_wait_timeout: skip",
			message: "field 'on_wait_timeout': needs wait_for",
		},
		{
			name:    "SkipWithoutLimit",
			fields:  "wait_for: https://api.github.com\n    on_wait_timeout: skip",
			message: "field 'on_wait_timeout': needs wait_timeout_sec",
		},
		{
			name:    "SkipWithNoLimit",
			fields:  "wait_for: https://api.github.com\n    wait_timeout_sec: 0\n    on_wait_timeout: fail",
			message: "field 'on_wait_timeout': needs wait_timeout_sec",
		},
		{
			// A typing mistake does not become a file that never exists.
			name:    "Typo",
			fields:  "wait_for: internt", //nolint:misspell // the typo is the input under test
			message: "field 'wait_for': must be internet, none, a URL, or a path that starts with /, ~/, ./, or ../",
		},
		{
			// A drive without a separator names a folder relative to the
			// current one of that drive.
			name:    "DriveRelative",
			fields:  "wait_for: 'C:data'",
			message: "must be internet, none, a URL, or a path",
		},
		{
			name:    "FileURL",
			fields:  "wait_for: file:///data/ready",
			message: "must start with http://, https://, or tcp://",
		},
		{
			name:    "HomeOfAnotherUser",
			fields:  "wait_for: ~bob/inbox",
			message: "must be internet, none, a URL, or a path that starts with /, ~/, ./, or ../",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := loadPublishStep(t, tt.fields)
			require.ErrorContains(t, err, tt.message)
			// No error repeats a condition, since a URL can hold a token.
			require.NotContains(t, err.Error(), "files.example.com")
		})
	}
}

// Each field of the wait in defaults applies on its own to each kind of
// step that does not set the same field. none and 0 on the step count.
func TestWaitForDefaults(t *testing.T) {
	t.Parallel()

	const defaultWait = `
defaults:
  wait_for: https://api.github.com
  wait_timeout_sec: 60
`
	// Each place puts the fields of a step where a step of its kind stands,
	// and returns that step of the built DAG.
	places := []struct {
		name string
		yaml func(fields string) string
		step func(dag *ir.DAG) ir.Step
		// limit is the longest wait of a step that sets no limit.
		limit time.Duration
	}{
		{
			name: "Step",
			yaml: func(fields string) string {
				return "steps:\n  - id: publish\n    run: ./publish.sh\n    " + fields
			},
			step: func(dag *ir.DAG) ir.Step { return dag.Steps[0] },
		},
		{
			name: "Handler",
			yaml: func(fields string) string {
				return "steps:\n  - run: ./publish.sh\nhandler_on:\n  failure:\n    run: ./notify.sh\n    " + fields
			},
			step:  func(dag *ir.DAG) ir.Step { return *dag.HandlerOn.Failure },
			limit: time.Hour,
		},
		{
			name: "ForeachBody",
			yaml: func(fields string) string {
				return "steps:\n  - id: each\n    foreach:\n      items: [a]\n      steps:\n        - id: publish\n          run: ./publish.sh\n          " +
					strings.ReplaceAll(fields, "\n    ", "\n          ")
			},
			step: func(dag *ir.DAG) ir.Step { return dag.Steps[0].Foreach.Steps[0] },
		},
		{
			name: "CustomStepType",
			yaml: func(fields string) string {
				return "step_types:\n  publish:\n    type: command\n    input_schema: {type: object}\n    template:\n      command: ./publish.sh\n" +
					"steps:\n  - type: publish\n    " + fields
			},
			step: func(dag *ir.DAG) ir.Step { return dag.Steps[0] },
		},
	}
	cases := []struct {
		name   string
		fields string
		// want is nil for a step that does not wait.
		want func(limit time.Duration) *ir.WaitFor
	}{
		{
			name: "Absent",
			want: func(time.Duration) *ir.WaitFor {
				return &ir.WaitFor{Conditions: []string{"https://api.github.com"}, Timeout: time.Minute, OnTimeout: ir.WaitTimeoutFail, TimeoutSet: true}
			},
		},
		{
			name:   "None",
			fields: "wait_for: none",
			want:   func(time.Duration) *ir.WaitFor { return nil },
		},
		{
			name:   "Zero",
			fields: "wait_timeout_sec: 0",
			want: func(limit time.Duration) *ir.WaitFor {
				return &ir.WaitFor{Conditions: []string{"https://api.github.com"}, Timeout: limit, OnTimeout: ir.WaitTimeoutFail, TimeoutSet: true}
			},
		},
		{
			// The step's wait_for replaces the one of defaults, and keeps its limit.
			name:   "OwnCondition",
			fields: "wait_for: 'tcp://db.example.com:5432'",
			want: func(time.Duration) *ir.WaitFor {
				return &ir.WaitFor{Conditions: []string{"tcp://db.example.com:5432"}, Timeout: time.Minute, OnTimeout: ir.WaitTimeoutFail, TimeoutSet: true}
			},
		},
	}
	for _, place := range places {
		for _, tc := range cases {
			t.Run(place.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				dag, err := LoadYAML(context.Background(), []byte(defaultWait+place.yaml(tc.fields)+"\n"))
				require.NoError(t, err)
				require.Equal(t, tc.want(place.limit), place.step(dag).WaitFor)
			})
		}
	}
}

// A field of defaults in the DAG replaces the same field of the base config,
// also with none or 0, and leaves the other fields of the base config.
func TestWaitForDefaultsOverBaseConfig(t *testing.T) {
	t.Parallel()

	base := WithBaseConfigContent([]byte(`
defaults:
  wait_for: https://api.github.com
  wait_timeout_sec: 60
  on_wait_timeout: skip
`))
	tests := []struct {
		name     string
		defaults string
		want     *ir.WaitFor
	}{
		{
			name: "Base",
			want: &ir.WaitFor{Conditions: []string{"https://api.github.com"}, Timeout: time.Minute, OnTimeout: ir.WaitTimeoutSkip, TimeoutSet: true},
		},
		{
			name:     "None",
			defaults: "wait_for: none",
		},
		{
			name:     "Zero",
			defaults: "wait_timeout_sec: 0",
			want:     &ir.WaitFor{Conditions: []string{"https://api.github.com"}, OnTimeout: ir.WaitTimeoutSkip, TimeoutSet: true},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			yaml := "steps:\n  - id: publish\n    run: ./publish.sh\n"
			if tt.defaults != "" {
				yaml = "defaults:\n  " + tt.defaults + "\n" + yaml
			}
			dag, err := LoadYAML(context.Background(), []byte(yaml), base)
			require.NoError(t, err)
			require.Equal(t, tt.want, dag.Steps[0].WaitFor)
		})
	}
}

// What a step takes from defaults counts for the rules that link the fields,
// but a field of defaults alone needs no wait_for.
func TestWaitForDefaultsRules(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		defaults string
		fields   string
		message  string
	}{
		{
			name:     "Invalid",
			defaults: "wait_for: ftp://files.example.com",
			message:  "field 'defaults.wait_for': must start with",
		},
		{
			name:     "InvalidTimeout",
			defaults: "wait_timeout_sec: soon",
			message:  "field 'defaults.wait_timeout_sec': must be a whole number of seconds",
		},
		{
			// No silent skip: nothing sets the longest wait.
			name:     "SkipWithoutLimit",
			defaults: "on_wait_timeout: skip",
			fields:   "wait_for: https://api.github.com",
			message:  "field 'on_wait_timeout': needs wait_timeout_sec",
		},
		{
			name:     "SkipWithoutLimitFromDefaults",
			defaults: "wait_for: https://api.github.com\n  on_wait_timeout: skip",
			message:  "field 'on_wait_timeout': needs wait_timeout_sec",
		},
		{
			// The 0 removes the limit on purpose, so the skip of defaults is
			// not silent.
			name:     "NoLimitWithSkipFromDefaults",
			defaults: "wait_for: https://api.github.com\n  wait_timeout_sec: 60\n  on_wait_timeout: skip",
			fields:   "wait_timeout_sec: 0",
		},
		{
			name:     "LimitWithoutWaitFor",
			defaults: "wait_timeout_sec: 60\n  on_wait_timeout: skip",
		},
		{
			name:     "TimeoutWithWaitForOfDefaults",
			defaults: "wait_for: https://api.github.com",
			fields:   "wait_timeout_sec: 60\n    on_wait_timeout: skip",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := LoadYAML(context.Background(), []byte("defaults:\n  "+tt.defaults+`
steps:
  - id: publish
    run: ./publish.sh
    `+tt.fields+"\n"))
			if tt.message == "" {
				require.NoError(t, err)
				return
			}
			require.ErrorContains(t, err, tt.message)
		})
	}
}

// A step that cannot wait ignores the defaults, and refuses the fields of a
// wait of its own. The error leaves out the condition, which can hold a
// token.
func TestWaitForStepsThatCannotWait(t *testing.T) {
	t.Parallel()

	steps := []struct {
		name    string
		step    string
		message string
	}{
		{
			name:    "HumanTask",
			step:    "id: review\n    action: human.task\n    with: {prompt: Review}",
			message: "action human.task does not support ",
		},
		{
			name:    "DAGRunWithNodes",
			step:    "id: deploy\n    action: dag.run\n    with: {dag: child}\n    nodes: web",
			message: "a dag.run step with nodes runs another DAG on each node; put wait_for on the steps of the called DAG",
		},
	}
	for _, tt := range steps {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := LoadYAML(context.Background(), []byte(`
defaults:
  wait_for: https://api.github.com
  wait_timeout_sec: 60
  on_wait_timeout: skip
steps:
  - `+tt.step+"\n"))
			require.NoError(t, err)
			require.Nil(t, dag.Steps[0].WaitFor)

			for _, field := range []string{
				"wait_for: 'https://api.github.com/?token=secret'",
				"wait_for: ['https://api.github.com/?token=secret']",
				"wait_timeout_sec: 60",
				"on_wait_timeout: skip",
			} {
				key, _, _ := strings.Cut(field, ":")
				_, err := LoadYAML(context.Background(), []byte("steps:\n  - "+tt.step+"\n    "+field+"\n"))
				require.ErrorContains(t, err, tt.message, field)
				require.ErrorContains(t, err, key)
				require.NotContains(t, err.Error(), "token=secret")
			}
		})
	}
}

// A handler without a longest wait waits for an hour at most, also in the
// body of its foreach.
func TestWaitForInHandler(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: publish
    run: ./publish.sh
handler_on:
  failure:
    run: ./notify.sh
    wait_for: https://hooks.slack.com
    on_wait_timeout: skip
  exit:
    foreach:
      items: [a, b]
      steps:
        - id: notify
          run: ./notify.sh
          wait_for: https://hooks.slack.com
`))
	require.NoError(t, err)
	require.Equal(t, &ir.WaitFor{Conditions: []string{"https://hooks.slack.com"}, Timeout: time.Hour, OnTimeout: ir.WaitTimeoutSkip},
		dag.HandlerOn.Failure.WaitFor)
	require.Equal(t, time.Hour, dag.HandlerOn.Exit.Foreach.Steps[0].WaitFor.Timeout)
}

// The wait of a handler over the same handler of the base config replaces the
// inherited wait as a whole, also with none from defaults when the handler
// says what it runs. A handler that changes neither keeps the inherited wait,
// and takes its own from defaults when the inherited handler has none.
func TestWaitForInHandlerOverBaseConfig(t *testing.T) {
	t.Parallel()

	base := WithBaseConfigContent([]byte(`
handler_on:
  failure:
    run: ./notify.sh
    wait_for: https://hooks.example.com
  success:
    run: ./notify.sh
`))
	hourOn := func(condition string) *ir.WaitFor {
		return &ir.WaitFor{Conditions: []string{condition}, Timeout: time.Hour, OnTimeout: ir.WaitTimeoutFail}
	}
	tests := []struct {
		name     string
		defaults string
		// on is the handler of the DAG: failure, whose inherited handler
		// waits, or success, whose inherited handler does not.
		on      string
		handler string
		want    *ir.WaitFor
		// command is what the handler runs.
		command string
	}{
		{name: "None", on: "failure", handler: "wait_for: none", command: "./notify.sh"},
		{
			name:    "OtherCondition",
			on:      "failure",
			handler: "wait_for: https://alerts.example.com",
			want:    hourOn("https://alerts.example.com"),
			command: "./notify.sh",
		},
		{name: "NoneInDefaults", defaults: "wait_for: none", on: "failure", handler: "run: ./alert.sh", command: "./alert.sh"},
		{
			name:     "OtherField",
			defaults: "wait_for: https://status.example.com",
			on:       "failure",
			handler:  "env: [CHANNEL=ops]",
			want:     hourOn("https://hooks.example.com"),
			command:  "./notify.sh",
		},
		{
			name:     "OtherFieldWithoutInheritedWait",
			defaults: "wait_for: https://status.example.com",
			on:       "success",
			handler:  "env: [CHANNEL=ops]",
			want:     hourOn("https://status.example.com"),
			command:  "./notify.sh",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			yaml := "steps:\n  - id: publish\n    run: ./publish.sh\n    wait_for: none\n" +
				"handler_on:\n  " + tt.on + ":\n    " + tt.handler + "\n"
			if tt.defaults != "" {
				yaml = "defaults:\n  " + tt.defaults + "\n" + yaml
			}
			dag, err := LoadYAML(context.Background(), []byte(yaml), base)
			require.NoError(t, err)
			handler := dag.HandlerOn.Failure
			if tt.on == "success" {
				handler = dag.HandlerOn.Success
			}
			require.Equal(t, tt.want, handler.WaitFor)
			require.Equal(t, tt.command, handler.Commands[0].CmdWithArgs)
		})
	}
}

// A scheduled DAG warns once about all steps that can wait without limit.
func TestWaitForScheduleWarning(t *testing.T) {
	t.Parallel()

	const schedule = "schedule: '*/10 * * * *'\n"
	// waiting returns steps that wait without limit, one for each name.
	waiting := func(names ...string) string {
		yaml := "steps:\n"
		for _, name := range names {
			yaml += "  - id: " + name + "\n    run: ./" + name + ".sh\n    wait_for: https://api.github.com\n"
		}
		return yaml
	}
	// A step in the body of a foreach counts for its foreach step. A step
	// with a limit and a handler do not count.
	mixed := waiting("fetch", "upload") + `  - id: sync
    foreach:
      items: [a]
      steps:
        - id: copy
          run: ./copy.sh
          wait_for: https://api.github.com
  - id: report
    run: ./report.sh
    wait_for: https://api.github.com
    wait_timeout_sec: 60
handler_on:
  failure:
    run: ./notify.sh
    wait_for: https://hooks.slack.com
`
	const tail = " can wait without limit, and the schedule starts no other run meanwhile; " +
		"set wait_timeout_sec, or 0 when this is intended"
	tests := []struct {
		name string
		yaml string
		// want is the subject of the warning, or empty for none.
		want string
	}{
		{name: "OneStep", yaml: schedule + waiting("fetch"), want: "the step fetch"},
		{name: "TwoSteps", yaml: schedule + waiting("fetch", "upload"), want: "the steps fetch and upload"},
		{name: "ThreeSteps", yaml: schedule + mixed, want: "the steps fetch, upload and sync"},
		{name: "NoSchedule", yaml: mixed},
		{name: "StopScheduleOnly", yaml: "schedule: {stop: '0 18 * * *'}\n" + mixed},
		{name: "DAGTimeout", yaml: schedule + "timeout_sec: 3600\n" + mixed},
		{name: "IntendedOnStep", yaml: schedule + waiting("fetch") + "    wait_timeout_sec: 0\n"},
		{name: "IntendedInDefaults", yaml: schedule + "defaults:\n  wait_timeout_sec: 0\n" + mixed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := LoadYAML(context.Background(), []byte(tt.yaml))
			require.NoError(t, err)
			var got []string
			for _, warning := range dag.BuildWarnings {
				if subject, ok := strings.CutSuffix(warning, tail); ok {
					got = append(got, subject)
				}
			}
			if tt.want == "" {
				require.Empty(t, got)
				return
			}
			require.Equal(t, []string{tt.want}, got)
		})
	}
}
