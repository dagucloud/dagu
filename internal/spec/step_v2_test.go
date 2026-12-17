// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"context"
	"fmt"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestStepSchemaV2_Run(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: hello
    run: echo hello
    with:
      shell: bash -e
      shell_args: [-c]
      shell_packages: [curl]
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "hello", step.ID)
	require.Len(t, step.Commands, 1)
	assert.Equal(t, "echo", step.Commands[0].Command)
	assert.Equal(t, []string{"hello"}, step.Commands[0].Args)
	assert.Equal(t, "bash", step.Shell)
	assert.Equal(t, []string{"-e", "-c"}, step.ShellArgs)
	assert.Equal(t, []string{"curl"}, step.ShellPackages)
}

func TestStepSchemaV2_RunRejectsMixedExecutionFields(t *testing.T) {
	t.Parallel()

	_, err := LoadYAML(context.Background(), []byte(`
steps:
  - run: echo hello
    command: echo legacy
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `run cannot be used together with command`)
}

func TestExternalJobsRequireHostCommands(t *testing.T) {
	t.Parallel()
	dag, err := LoadYAML(t.Context(), []byte("steps:\n  - run: echo hello\n    external_jobs: true\n"))
	require.NoError(t, err)
	require.True(t, dag.Steps[0].TrackExternalJobs)

	_, err = LoadYAML(t.Context(), []byte("steps:\n  - action: noop\n    external_jobs: true\n"))
	require.ErrorContains(t, err, "external_jobs requires a host command or shell step")
}

func TestStepSchemaV2_ActionDagRunParallel(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: fanout
    parallel:
      items:
        - id: a
          region: us
      max_concurrent: 3
    action: dag.run
    with:
      dag: account_workflow
      params:
        account_id: ${ITEM.id}
        region: ${ITEM.region}
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, ir.ExecutorTypeParallel, step.ExecutorConfig.Type)
	require.NotNil(t, step.SubDAG)
	assert.Equal(t, "account_workflow", step.SubDAG.Name)
	assert.Contains(t, step.SubDAG.Params, `${ITEM.id}`)
	assert.Contains(t, step.SubDAG.Params, `${ITEM.region}`)
	require.NotNil(t, step.Parallel)
	assert.Equal(t, 3, step.Parallel.MaxConcurrent)
	require.Len(t, step.Parallel.Items, 1)
	assert.Equal(t, "a", step.Parallel.Items[0].Params["id"])
}

func TestStepSchemaV2_ActionDagEnqueue(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: enqueue_child
    action: dag.enqueue
    with:
      dag: account_workflow
      params:
        account_id: "42"
      queue: background
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, ir.ExecutorTypeDAGEnqueue, step.ExecutorConfig.Type)
	require.NotNil(t, step.SubDAG)
	assert.Equal(t, "account_workflow", step.SubDAG.Name)
	assert.Contains(t, step.SubDAG.Params, `account_id="42"`)
	assert.Equal(t, "background", step.ExecutorConfig.Config["queue"])
}

func TestStepSchemaV2_ActionDagEnqueueParallel(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: enqueue_fanout
    parallel:
      items:
        - id: a
          region: us
        - id: b
          region: eu
      max_concurrent: 2
    action: dag.enqueue
    with:
      dag: account_workflow
      params:
        account_id: ${ITEM.id}
        region: ${ITEM.region}
      queue: background
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, ir.ExecutorTypeDAGEnqueue, step.ExecutorConfig.Type)
	require.NotNil(t, step.SubDAG)
	assert.Equal(t, "account_workflow", step.SubDAG.Name)
	assert.Contains(t, step.SubDAG.Params, `${ITEM.id}`)
	assert.Contains(t, step.SubDAG.Params, `${ITEM.region}`)
	assert.Equal(t, "background", step.ExecutorConfig.Config["queue"])
	require.NotNil(t, step.Parallel)
	assert.Equal(t, 2, step.Parallel.MaxConcurrent)
	require.Len(t, step.Parallel.Items, 2)
	assert.Equal(t, "a", step.Parallel.Items[0].Params["id"])
	assert.Equal(t, "eu", step.Parallel.Items[1].Params["region"])
}

func TestStepSchemaV2_ActionParallelRejectsNonDAG(t *testing.T) {
	t.Parallel()

	_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: invalid
    parallel: [a, b]
    action: http.request
    with:
      method: GET
      url: https://example.com
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `parallel currently requires action: dag.run or dag.enqueue`)
}

func TestStepSchemaV2_SourceAction(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: notify
    action: source:github.com/acme/dagu-actions-slack@v1
    with:
      channel: "#ops"
      text: done
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "notify", step.ID)
	assert.Equal(t, ir.ExecutorTypeAction, step.ExecutorConfig.Type)
	assert.Equal(t, "source:github.com/acme/dagu-actions-slack@v1", step.ExecutorConfig.Config["ref"])
	assert.Equal(t, map[string]any{
		"channel": "#ops",
		"text":    "done",
	}, step.ExecutorConfig.Config["input"])
}

func TestStepSchemaV2_GitHubAction(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: notify
    action: acme/dagu-actions-slack@v1
    with:
      channel: "#ops"
      text: done
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, ir.ExecutorTypeAction, step.ExecutorConfig.Type)
	assert.Equal(t, "acme/dagu-actions-slack@v1", step.ExecutorConfig.Config["ref"])
	assert.Equal(t, map[string]any{
		"channel": "#ops",
		"text":    "done",
	}, step.ExecutorConfig.Config["input"])
}

func TestStepSchemaV2_OfficialActionShorthand(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: notify
    action: slack@v1
    with:
      channel: "#ops"
      text: done
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, ir.ExecutorTypeAction, step.ExecutorConfig.Type)
	assert.Equal(t, "slack@v1", step.ExecutorConfig.Config["ref"])
	assert.Equal(t, map[string]any{
		"channel": "#ops",
		"text":    "done",
	}, step.ExecutorConfig.Config["input"])
}

func TestStepSchemaV2_ActionRejectsPackagePrefix(t *testing.T) {
	t.Parallel()

	_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: notify
    action: pkg:dagu-actions/slack.notify@1.2.3
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "owner/repo@version")
}

func TestStepSchemaV2_ActionRejectsUnsafeGitHubVersion(t *testing.T) {
	t.Parallel()

	_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: notify
    action: acme/dagu-actions-slack@-main
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "owner/repo@version")
}

func TestStepSchemaV2_SourceActionRejectsUnsafeRefs(t *testing.T) {
	t.Parallel()

	for _, tt := range []struct {
		name    string
		action  string
		message string
	}{
		{
			name:    "missing version",
			action:  "source:github.com/acme/dagu-actions-slack",
			message: "source:target@version",
		},
		{
			name:    "unsafe version",
			action:  "source:github.com/acme/dagu-actions-slack@-main",
			message: "invalid action version",
		},
		{
			name:    "path traversal version",
			action:  "source:github.com/acme/dagu-actions-slack@feature/../main",
			message: "invalid action version",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: notify
    action: `+tt.action+`
`))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.message)
		})
	}
}

func TestStepSchemaV2_ExplicitActionExecutor(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: notify
    type: action
    with:
      ref: acme/dagu-actions-slack@v1
      input:
        channel: "#ops"
        text: done
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, ir.ExecutorTypeAction, step.ExecutorConfig.Type)
	assert.Equal(t, "acme/dagu-actions-slack@v1", step.ExecutorConfig.Config["ref"])
	assert.Equal(t, map[string]any{
		"channel": "#ops",
		"text":    "done",
	}, step.ExecutorConfig.Config["input"])
}

func TestStepSchemaV2_ActionHTTPRequest(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: request
    action: http.request
    with:
      method: POST
      url: https://example.com/api
      headers:
        X-Test: ok
      body: '{"ok":true}'
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "http", step.ExecutorConfig.Type)
	assert.Empty(t, step.Commands)
	assert.Equal(t, "POST", step.ExecutorConfig.Config["method"])
	assert.Equal(t, "https://example.com/api", step.ExecutorConfig.Config["url"])
	assert.Equal(t, `{"ok":true}`, step.ExecutorConfig.Config["body"])
}

func TestStepSchemaV2_ActionDockerRunAllowsImageDefaultCommand(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: run_image_default
    action: docker.run
    with:
      image: alpine:3.20
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "docker", step.ExecutorConfig.Type)
	assert.Empty(t, step.Commands)
	assert.Equal(t, "alpine:3.20", step.ExecutorConfig.Config["image"])
}

func TestStepSchemaV2_ActionGitCheckout(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: checkout
    action: git.checkout
    with:
      repository: https://example.com/acme/app.git
      ref: main
      path: ./workspace/app
      depth: 1
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "git", step.ExecutorConfig.Type)
	require.Len(t, step.Commands, 1)
	assert.Equal(t, "checkout", step.Commands[0].Command)
	assert.Equal(t, "https://example.com/acme/app.git", step.ExecutorConfig.Config["repository"])
	assert.Equal(t, "main", step.ExecutorConfig.Config["ref"])
	assert.Equal(t, "./workspace/app", step.ExecutorConfig.Config["path"])
	assert.Equal(t, uint64(1), step.ExecutorConfig.Config["depth"])
}

func TestStepSchemaV2_ActionJQFilterData(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: pick_name
    action: jq.filter
    with:
      filter: .name
      data:
        name: Alice
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "jq", step.ExecutorConfig.Type)
	require.Len(t, step.Commands, 1)
	assert.Equal(t, ".name", step.Commands[0].CmdWithArgs)
	assert.JSONEq(t, `{"name":"Alice"}`, step.Script)
}

func TestStepSchemaV2_ActionJQFilterMultilineFilter(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: late
    action: jq.filter
    with:
      filter: |
        map(select(.answered != .original))
        | length
      data:
        - {original: "10/10", answered: "10/17"}
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	require.Len(t, step.Commands, 1)
	assert.Equal(t, "map(select(.answered != .original))\n| length\n", step.Commands[0].CmdWithArgs)
	assert.JSONEq(t, `[{"original":"10/10","answered":"10/17"}]`, step.Script)
}

func TestStepSchemaV2_ActionJQFilterRejectsDataAndInput(t *testing.T) {
	t.Parallel()

	_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: pick_name
    action: jq.filter
    with:
      filter: .name
      data:
        name: Alice
      input: /tmp/input.json
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `jq.filter does not allow both with.data and with.input`)
}

func TestStepSchemaV2_ActionJSRun(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: links
    action: js.run
    with:
      input: {html: "<a href='/x'>"}
      script: |
        return `+"`${input.html}`"+`;
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "js", step.ExecutorConfig.Type)
	assert.Equal(t, "return `${input.html}`;", step.Script)
	assert.Equal(t, map[string]any{"html": "<a href='/x'>"}, step.ExecutorConfig.Config["input"])
	assert.NotContains(t, step.ExecutorConfig.Config, "script")
}

func TestStepSchemaV2_ActionJSRunErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		with string
		err  string
	}{
		{name: "missing script", with: "input: 1", err: "with.script is required"},
		{name: "blank script", with: "script: '  '", err: "with.script must be a non-empty string"},
		{name: "both inputs", with: "script: return 1\n      input: 1\n      input_file: /tmp/x", err: "js.run does not allow both with.input and with.input_file"},
		{
			name: "unknown field",
			with: "script: return 1\n      inputs: {n: '5'}",
			err:  `invalid js config: validating root: unexpected additional properties ["inputs"]; did you mean "input" instead of "inputs"?`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: s
    action: js.run
    with:
      `+tt.with+`
`))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.err)
		})
	}
}

func TestStepSchemaV2_ActionJSRunAcceptsEveryField(t *testing.T) {
	t.Parallel()

	for _, with := range []string{
		"input: '5'\n      format: text\n      timeout: 5s",
		"input_file: data.json\n      format: json\n      timeout: 30",
	} {
		_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: s
    action: js.run
    with:
      script: return input
      `+with+`
`))
		require.NoError(t, err, with)
	}
}

func TestStepSchemaV2_ActionTemplateReference(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: render
    action: template.render
    with:
      template_ref: ${env.TEMPLATE}
      data:
        name: Alice
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "template", step.ExecutorConfig.Type)
	assert.Empty(t, step.Script)
	assert.Equal(t, "${env.TEMPLATE}", step.ExecutorConfig.Config["template_ref"])
	assert.Equal(t, map[string]any{"name": "Alice"}, step.ExecutorConfig.Config["data"])
}

func TestStepSchemaV2_ActionTemplateRequiresOneUnambiguousSource(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		with string
		err  string
	}{
		{
			name: "missing source",
			with: "data: {name: Alice}",
			err:  "requires exactly one of with.template or with.template_ref",
		},
		{
			name: "both sources",
			with: "template: hello\n      template_ref: ${env.TEMPLATE}",
			err:  "requires exactly one of with.template or with.template_ref",
		},
		{
			name: "bare name",
			with: "template_ref: TEMPLATE",
			err:  "must be one complete scoped value reference",
		},
		{
			name: "mixed reference",
			with: "template_ref: prefix-${env.TEMPLATE}",
			err:  "must be one complete scoped value reference",
		},
		{
			name: "legacy alias",
			with: "template_ref: ${run.id}",
			err:  "must be one complete scoped value reference",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: render
    action: template.render
    with:
      `+tt.with+`
`))
			require.ErrorContains(t, err, tt.err)
		})
	}
}

func TestStepSchemaV2_ActionTemplateFields(t *testing.T) {
	t.Parallel()

	const yaml = `
steps:
  - id: render
    action: template.render
    with:
      template: "Hello, {{ .name }}"
      %s: {name: Alice}
      output: hello.txt
`
	_, err := LoadYAML(context.Background(), fmt.Appendf(nil, yaml, "data"))
	require.NoError(t, err)

	_, err = LoadYAML(context.Background(), fmt.Appendf(nil, yaml, "datas"))
	require.ErrorContains(t, err, `invalid template config: validating root: unexpected additional properties ["datas"]; did you mean "data" instead of "datas"?`)
}

func TestStepSchemaV2_ActionDataConvert(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: convert_users
    action: data.convert
    with:
      from: csv
      to: json
      data: |
        name,age
        Alice,30
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "data", step.ExecutorConfig.Type)
	require.Len(t, step.Commands, 1)
	assert.Equal(t, "convert", step.Commands[0].Command)
	require.NotNil(t, step.ExecutorConfig.Config)
	assert.Equal(t, "csv", step.ExecutorConfig.Config["from"])
	assert.Equal(t, "json", step.ExecutorConfig.Config["to"])
	assert.Contains(t, step.ExecutorConfig.Config, "data")
}

func TestStepSchemaV2_ActionDataPick(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: pick_image
    action: data.pick
    with:
      from: yaml
      select: .spec.containers[0].image
      raw: true
      data:
        spec:
          containers:
            - image: nginx:1.27
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "data", step.ExecutorConfig.Type)
	require.Len(t, step.Commands, 1)
	assert.Equal(t, "pick", step.Commands[0].Command)
	require.NotNil(t, step.ExecutorConfig.Config)
	assert.Equal(t, "yaml", step.ExecutorConfig.Config["from"])
	assert.Equal(t, ".spec.containers[0].image", step.ExecutorConfig.Config["select"])
	assert.Equal(t, true, step.ExecutorConfig.Config["raw"])
}

func TestStepSchemaV2_ActionSQLQuery(t *testing.T) {
	t.Parallel()

	tests := []struct {
		action       string
		executorType string
		dsn          string
	}{
		{
			action:       "postgres.query",
			executorType: "postgres",
			dsn:          "${DATABASE_URL}",
		},
		{
			action:       "sqlite.query",
			executorType: "sqlite",
			dsn:          ":memory:",
		},
	}

	for _, tt := range tests {
		t.Run(tt.action, func(t *testing.T) {
			t.Parallel()

			dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: query_users
    action: `+tt.action+`
    with:
      dsn: "`+tt.dsn+`"
      query: SELECT 1 AS ok
      output_format: jsonl
`))
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)

			step := dag.Steps[0]
			assert.Equal(t, tt.executorType, step.ExecutorConfig.Type)
			require.Len(t, step.Commands, 1)
			assert.Equal(t, "SELECT", step.Commands[0].Command)
			assert.Equal(t, "SELECT 1 AS ok", step.Commands[0].CmdWithArgs)
			require.NotNil(t, step.ExecutorConfig.Config)
			assert.Equal(t, tt.dsn, step.ExecutorConfig.Config["dsn"])
			assert.Equal(t, "jsonl", step.ExecutorConfig.Config["output_format"])
			assert.NotContains(t, step.ExecutorConfig.Config, "query")
		})
	}
}

func TestStepSchemaV2_ActionSQLImport(t *testing.T) {
	t.Parallel()

	tests := []struct {
		action       string
		executorType string
		dsn          string
	}{
		{
			action:       "postgres.import",
			executorType: "postgres",
			dsn:          "${DATABASE_URL}",
		},
		{
			action:       "sqlite.import",
			executorType: "sqlite",
			dsn:          "/data/users.sqlite",
		},
	}

	for _, tt := range tests {
		t.Run(tt.action, func(t *testing.T) {
			t.Parallel()

			dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: import_users
    action: `+tt.action+`
    with:
      dsn: "`+tt.dsn+`"
      import:
        input_file: /data/users.csv
        table: users
`))
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)

			step := dag.Steps[0]
			assert.Equal(t, tt.executorType, step.ExecutorConfig.Type)
			assert.Empty(t, step.Commands)
			require.NotNil(t, step.ExecutorConfig.Config)
			assert.Equal(t, tt.dsn, step.ExecutorConfig.Config["dsn"])
			assert.Contains(t, step.ExecutorConfig.Config, "import")
		})
	}
}

func TestStepSchemaV2_ActionClickHouseQuery(t *testing.T) {
	t.Parallel()

	t.Run("InlineQuery", func(t *testing.T) {
		t.Parallel()

		dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: rollup
    action: clickhouse.query
    with:
      url: "${CLICKHOUSE_URL}"
      query: |
        INSERT INTO daily SELECT * FROM raw WHERE day = {day:Date};
        SELECT count() FROM daily
      params:
        day: "2024-01-02"
      settings:
        readonly: 0
      output_format: csv
`))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		// A multi-line query becomes the step script.
		step := dag.Steps[0]
		assert.Equal(t, "clickhouse", step.ExecutorConfig.Type)
		assert.Empty(t, step.Commands)
		assert.Contains(t, step.Script, "INSERT INTO daily SELECT * FROM raw WHERE day = {day:Date};")
		assert.Contains(t, step.Script, "SELECT count() FROM daily")
		assert.Equal(t, "${CLICKHOUSE_URL}", step.ExecutorConfig.Config["url"])
		assert.Equal(t, "csv", step.ExecutorConfig.Config["output_format"])
		assert.NotContains(t, step.ExecutorConfig.Config, "query")
	})

	t.Run("SingleLineQuery", func(t *testing.T) {
		t.Parallel()

		dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: one
    action: clickhouse.query
    with:
      url: http://localhost:8123
      query: "SELECT `+"`a;b`"+`, 'it''s' FROM t WHERE x = {x:String}; SELECT 2"
`))
		require.NoError(t, err)
		step := dag.Steps[0]
		require.Len(t, step.Commands, 1)
		assert.Equal(t, "SELECT `a;b`, 'it''s' FROM t WHERE x = {x:String}; SELECT 2", step.Commands[0].CmdWithArgs)
	})

	t.Run("File", func(t *testing.T) {
		t.Parallel()

		dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: load
    action: clickhouse.query
    with:
      url: http://localhost:8123
      file: sql/load.sql
`))
		require.NoError(t, err)
		require.Len(t, dag.Steps, 1)

		step := dag.Steps[0]
		assert.Equal(t, "clickhouse", step.ExecutorConfig.Type)
		assert.Empty(t, step.Commands)
		assert.Equal(t, "sql/load.sql", step.ExecutorConfig.Config["file"])
	})

	for _, tt := range []struct {
		name    string
		with    string
		message string
	}{
		{"NeitherQueryNorFile", "url: http://localhost:8123", "with.query or with.file is required"},
		{"BothQueryAndFile", "url: http://localhost:8123\n      query: SELECT 1\n      file: q.sql", "mutually exclusive"},
		{"MissingURL", "query: SELECT 1", "url is required"},
		{"EmbeddedCredentials", "url: http://u:p@localhost:8123\n      query: SELECT 1", "credentials must not be embedded"},
		{"UnknownOption", "url: http://localhost:8123\n      query: SELECT 1\n      read_only: true", "read_only"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: bad
    action: clickhouse.query
    with:
      `+tt.with+`
`))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.message)
		})
	}
}

func TestStepSchemaV2_ActionFileOperations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		action string
		op     string
		with   string
	}{
		{
			action: "file.stat",
			op:     "stat",
			with:   "path: ./input.txt",
		},
		{
			action: "file.read",
			op:     "read",
			with:   "path: ./input.txt",
		},
		{
			action: "file.write",
			op:     "write",
			with: `path: ./output.txt
      content: hello`,
		},
		{
			action: "file.copy",
			op:     "copy",
			with: `source: ./input.txt
      destination: ./output.txt`,
		},
		{
			action: "file.move",
			op:     "move",
			with: `source: ./input.txt
      destination: ./output.txt`,
		},
		{
			action: "file.delete",
			op:     "delete",
			with:   "path: ./output.txt",
		},
		{
			action: "file.mkdir",
			op:     "mkdir",
			with:   "path: ./out",
		},
		{
			action: "file.list",
			op:     "list",
			with:   "path: ./out",
		},
	}

	for _, tt := range tests {
		t.Run(tt.action, func(t *testing.T) {
			t.Parallel()

			dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: file_step
    action: `+tt.action+`
    with:
      `+tt.with+`
`))
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)

			step := dag.Steps[0]
			assert.Equal(t, "file", step.ExecutorConfig.Type)
			require.Len(t, step.Commands, 1)
			assert.Equal(t, tt.op, step.Commands[0].Command)
			assert.NotEmpty(t, step.ExecutorConfig.Config)
		})
	}
}

func TestStepSchemaV2_ActionWaitOperations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		action string
		op     string
		with   string
	}{
		{
			action: "wait.duration",
			op:     "duration",
			with:   "duration: 10s",
		},
		{
			action: "wait.until",
			op:     "until",
			with:   "until: 2026-01-02T03:04:05Z",
		},
		{
			action: "wait.file",
			op:     "file",
			with: `path: ./ready.flag
      state: exists`,
		},
		{
			action: "wait.http",
			op:     "http",
			with: `url: https://example.com/health
      status: 204`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.action, func(t *testing.T) {
			t.Parallel()

			dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: wait_step
    action: `+tt.action+`
    with:
      `+tt.with+`
`))
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)

			step := dag.Steps[0]
			assert.Equal(t, "wait", step.ExecutorConfig.Type)
			require.Len(t, step.Commands, 1)
			assert.Equal(t, tt.op, step.Commands[0].Command)
			assert.NotEmpty(t, step.ExecutorConfig.Config)
		})
	}
}

func TestStepSchemaV2_ActionArtifactOperations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		action string
		op     string
		with   string
	}{
		{
			action: "artifact.write",
			op:     "write",
			with: `path: reports/summary.md
      content: hello`,
		},
		{
			action: "artifact.read",
			op:     "read",
			with:   "path: reports/summary.md",
		},
		{
			action: "artifact.list",
			op:     "list",
			with:   "path: reports",
		},
	}

	for _, tt := range tests {
		t.Run(tt.action, func(t *testing.T) {
			t.Parallel()

			dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: artifact_step
    action: `+tt.action+`
    with:
      `+tt.with+`
`))
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)

			step := dag.Steps[0]
			assert.Equal(t, "artifact", step.ExecutorConfig.Type)
			require.Len(t, step.Commands, 1)
			assert.Equal(t, tt.op, step.Commands[0].Command)
			assert.NotEmpty(t, step.ExecutorConfig.Config)
		})
	}
}

func TestStepSchemaV2_ActionArtifactListAllowsOmittedWith(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: list_artifacts
    action: artifact.list
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "artifact", step.ExecutorConfig.Type)
	require.Len(t, step.Commands, 1)
	assert.Equal(t, "list", step.Commands[0].Command)
	assert.Empty(t, step.ExecutorConfig.Config)
}

func TestStepSchemaV2_ActionOutputsWrite(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: publish_result
    action: outputs.write
    with:
      values:
        messageId: msg-123
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "outputs", step.ExecutorConfig.Type)
	require.Len(t, step.Commands, 1)
	assert.Equal(t, "write", step.Commands[0].Command)
	assert.Equal(t, map[string]any{"messageId": "msg-123"}, step.ExecutorConfig.Config["values"])
}

func TestStepSchemaV2_ActionStateOperations(t *testing.T) {
	t.Parallel()

	tests := []struct {
		action string
		op     string
		with   string
	}{
		{
			action: "state.set",
			op:     "set",
			with: `key: cursors/api
      value:
        last_id: 123`,
		},
		{
			action: "state.get",
			op:     "get",
			with:   "key: cursors/api",
		},
		{
			action: "state.diff",
			op:     "diff",
			with: `key: snapshots/api
      value:
        count: 10`,
		},
		{
			action: "state.list",
			op:     "list",
			with:   "prefix: cursors/",
		},
		{
			action: "state.delete",
			op:     "delete",
			with:   "key: cursors/api",
		},
	}

	for _, tt := range tests {
		t.Run(tt.action, func(t *testing.T) {
			t.Parallel()

			dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: state_step
    action: `+tt.action+`
    with:
      `+tt.with+`
`))
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)

			step := dag.Steps[0]
			assert.Equal(t, "state", step.ExecutorConfig.Type)
			require.Len(t, step.Commands, 1)
			assert.Equal(t, tt.op, step.Commands[0].Command)
			assert.NotEmpty(t, step.ExecutorConfig.Config)
		})
	}
}

func TestStepSchemaV2_StdoutArtifact(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: report
    run: ./generate-report
    stdout:
      artifact: reports/report.md
    stderr:
      artifact: reports/report.err
`))
	require.NoError(t, err)
	require.NotNil(t, dag.Artifacts)
	assert.True(t, dag.Artifacts.Enabled)
	require.Len(t, dag.Steps, 1)
	assert.Empty(t, dag.Steps[0].Stdout)
	assert.Equal(t, "reports/report.md", dag.Steps[0].StdoutArtifact)
	assert.Empty(t, dag.Steps[0].Stderr)
	assert.Equal(t, "reports/report.err", dag.Steps[0].StderrArtifact)
}

func TestStepSchemaV2_StdoutOutputs(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: emit_result
    run: ./emit-result
    stdout:
      artifact: reports/result.json
      outputs:
        fields:
          messageId:
            decode: json
            select: .id
          status:
            value: accepted
`))
	require.NoError(t, err)
	require.NotNil(t, dag.Artifacts)
	assert.True(t, dag.Artifacts.Enabled)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "reports/result.json", step.StdoutArtifact)
	require.NotNil(t, step.StdoutOutputs)
	require.Contains(t, step.StdoutOutputs.Fields, "messageId")
	messageID := step.StdoutOutputs.Fields["messageId"]
	assert.Equal(t, ir.StepOutputSourceStdout, messageID.From)
	assert.Equal(t, ir.StepOutputDecodeJSON, messageID.Decode)
	assert.Equal(t, ".id", messageID.Select)
	require.Contains(t, step.StdoutOutputs.Fields, "status")
	status := step.StdoutOutputs.Fields["status"]
	assert.True(t, status.HasValue)
	assert.Equal(t, "accepted", status.Value)
}

func TestStepSchemaV2_StdoutOutputsStringField(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: emit_result
    run: ./emit-result
    stdout:
      outputs: messageId
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	require.NotNil(t, dag.Steps[0].StdoutOutputs)
	assert.Equal(t, "messageId", dag.Steps[0].StdoutOutputs.Field)
}

func TestStepSchemaV2_StderrRejectsOutputs(t *testing.T) {
	t.Parallel()

	_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: emit_result
    run: ./emit-result
    stderr:
      outputs: messageId
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stderr.outputs is not supported")
}

func TestStepSchemaV2_StdoutArtifactRejectsDisabledArtifacts(t *testing.T) {
	t.Parallel()

	_, err := LoadYAML(context.Background(), []byte(`
artifacts:
  enabled: false
steps:
  - id: report
    run: ./generate-report
    stdout:
      artifact: reports/report.md
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "artifact outputs require artifacts.enabled to be true")
}

func TestStepSchemaV2_ActionHarnessStdin(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: review
    action: harness.run
    with:
      provider: codex
      prompt: Review this patch
      stdin: |
        diff --git a/main.go b/main.go
        ...
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "harness", step.ExecutorConfig.Type)
	require.Len(t, step.Commands, 1)
	assert.Equal(t, "Review this patch", step.Commands[0].CmdWithArgs)
	assert.Contains(t, step.Script, "diff --git")
	require.NotNil(t, step.ExecutorConfig.Config)
	assert.NotContains(t, step.ExecutorConfig.Config, "stdin")
}

func TestStepSchemaV2_CustomActions(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
actions:
  slack.notify:
    description: Send Slack notification
    input_schema:
      type: object
      additionalProperties: false
      required: [text]
      properties:
        text:
          type: string
    output_schema:
      type: object
      additionalProperties: false
      required: [ok]
      properties:
        ok:
          type: boolean
    template:
      action: http.request
      with:
        method: POST
        url: ${SLACK_WEBHOOK_URL}
        body: {$input: text}
steps:
  - action: slack.notify
    with:
      text: hello
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "slack.notify_1", step.Name)
	assert.Equal(t, "http", step.ExecutorConfig.Type)
	assert.Equal(t, "POST", step.ExecutorConfig.Config["method"])
	assert.Equal(t, "hello", step.ExecutorConfig.Config["body"])
	assert.Equal(t, "slack.notify", step.ExecutorConfig.Metadata["custom_type"])
	assert.Equal(t, "Send Slack notification", step.Description)
	require.NotNil(t, step.OutputSchema)
	assert.Equal(t, "object", step.OutputSchema["type"])
}

// KeepActionWith keeps the with that each action step writes, also the
// inputs that move into other fields, such as ssh.run's command, and the
// inputs of a custom action rather than its template's. A run step and a
// handler written with run keep none, and a load without the option keeps
// nothing.
func TestStepSchemaV2_KeepActionWith(t *testing.T) {
	t.Parallel()

	const yaml = `
actions:
  slack.notify:
    input_schema:
      type: object
      properties:
        text:
          type: string
    template:
      action: http.request
      with:
        method: POST
        url: https://hooks.example.invalid
        body: {$input: text}
steps:
  - id: deploy
    action: ssh.run
    with:
      host: prod.example.invalid
      command: ./deploy.sh ${params.tag}
  - id: notify
    action: slack.notify
    with:
      text: deployed ${params.tag}
  - id: wait
    action: noop
  - id: check
    run: ./check.sh
    with:
      shell: bash
handler_on:
  failure:
    action: log.write
    with:
      message: failed
  exit:
    run: ./cleanup.sh
`
	dag, err := LoadYAML(context.Background(), []byte(yaml), KeepActionWith())
	require.NoError(t, err)
	require.Len(t, dag.Steps, 4)
	assert.Equal(t, map[string]any{"host": "prod.example.invalid", "command": "./deploy.sh ${params.tag}"}, dag.Steps[0].ActionWith)
	assert.Equal(t, map[string]any{"text": "deployed ${params.tag}"}, dag.Steps[1].ActionWith)
	assert.Equal(t, map[string]any{}, dag.Steps[2].ActionWith)
	assert.Nil(t, dag.Steps[3].ActionWith)
	assert.Equal(t, map[string]any{"message": "failed"}, dag.HandlerOn.Failure.ActionWith)
	assert.Nil(t, dag.HandlerOn.Exit.ActionWith)

	dag, err = LoadYAML(context.Background(), []byte(yaml))
	require.NoError(t, err)
	for _, step := range dag.Steps {
		assert.Nil(t, step.ActionWith, step.Name)
	}
	assert.Nil(t, dag.HandlerOn.Failure.ActionWith)
}

func TestStepSchemaV2_CustomActionRejectsLegacyTemplateFields(t *testing.T) {
	t.Parallel()

	_, err := LoadYAML(context.Background(), []byte(`
actions:
  bad.notify:
    input_schema:
      type: object
    template:
      action: log.write
      command: echo legacy
      with:
        message: hello
steps:
  - action: bad.notify
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "template contains deprecated execution keys: [command]")
}

func TestStepSchemaV2_CustomActionErrorContext(t *testing.T) {
	t.Parallel()

	_, err := LoadYAML(context.Background(), []byte(`
actions:
  bad.log:
    input_schema:
      type: object
    template:
      action: log.write
      with: {}
steps:
  - action: bad.log
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `custom action "bad.log": failed to normalize expanded template`)
	assert.Contains(t, err.Error(), "with.message is required")
}

func TestStepSchemaV2_CustomActionsCanComposeCustomActions(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
actions:
  http.notify:
    input_schema:
      type: object
      additionalProperties: false
      required: [text]
      properties:
        text:
          type: string
    template:
      action: http.request
      with:
        method: POST
        url: ${WEBHOOK_URL}
        body: {$input: text}
  slack.notify:
    input_schema:
      type: object
      additionalProperties: false
      required: [text]
      properties:
        text:
          type: string
    template:
      action: http.notify
      with:
        text: {$input: text}
steps:
  - action: slack.notify
    with:
      text: hello
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "slack.notify_1", step.Name)
	assert.Equal(t, "http", step.ExecutorConfig.Type)
	assert.Equal(t, "POST", step.ExecutorConfig.Config["method"])
	assert.Equal(t, "hello", step.ExecutorConfig.Config["body"])
	assert.Equal(t, "slack.notify", step.ExecutorConfig.Metadata["custom_type"])
}

func TestStepSchemaV2_CustomActionsRejectRecursiveReferences(t *testing.T) {
	t.Parallel()

	_, err := LoadYAML(context.Background(), []byte(`
actions:
  loop.a:
    input_schema:
      type: object
    template:
      action: loop.b
  loop.b:
    input_schema:
      type: object
    template:
      action: loop.a
steps:
  - action: loop.a
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "recursive custom action reference: loop.a -> loop.b -> loop.a")
}

func TestStepSchemaV2_CustomActionsFromBaseConfig(t *testing.T) {
	t.Parallel()

	baseYAML := []byte(`
actions:
  greet:
    input_schema:
      type: object
      additionalProperties: false
      required: [message]
      properties:
        message:
          type: string
    template:
      run: echo {{ .input.message }}
`)

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - action: greet
    with:
      message: hello
`), WithBaseConfigContent(baseYAML))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "greet_1", step.Name)
	require.Len(t, step.Commands, 1)
	assert.Equal(t, "echo", step.Commands[0].Command)
	assert.Equal(t, []string{"hello"}, step.Commands[0].Args)
	assert.Equal(t, "greet", step.ExecutorConfig.Metadata["custom_type"])
}

func TestStepSchemaV2_HandlerSupportsRun(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - run: echo main
handler_on:
  success:
    run: echo success
`))
	require.NoError(t, err)
	require.NotNil(t, dag.HandlerOn.Success)
	require.Len(t, dag.HandlerOn.Success.Commands, 1)
	assert.Equal(t, "echo", dag.HandlerOn.Success.Commands[0].Command)
	assert.Equal(t, []string{"success"}, dag.HandlerOn.Success.Commands[0].Args)
}

func TestStepSchemaV2_PassEnv(t *testing.T) {
	t.Parallel()

	t.Run("All", func(t *testing.T) {
		t.Parallel()
		dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: fanout
    action: dag.run
    with:
      dag: child
    pass_env: true
`))
		require.NoError(t, err)
		require.NotNil(t, dag.Steps[0].SubDAG)
		require.NotNil(t, dag.Steps[0].SubDAG.PassEnv)
		assert.True(t, dag.Steps[0].SubDAG.PassEnv.All)
	})

	t.Run("List", func(t *testing.T) {
		t.Parallel()
		dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: fanout
    call: child
    pass_env: [TODAY, SINCE, GH_USER]
`))
		require.NoError(t, err)
		require.NotNil(t, dag.Steps[0].SubDAG.PassEnv)
		assert.False(t, dag.Steps[0].SubDAG.PassEnv.All)
		assert.Equal(t, []string{"TODAY", "SINCE", "GH_USER"}, dag.Steps[0].SubDAG.PassEnv.Names)
	})

	t.Run("DuplicatesRemoved", func(t *testing.T) {
		t.Parallel()
		dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: fanout
    call: child
    pass_env: [TODAY, " TODAY ", TODAY]
`))
		require.NoError(t, err)
		assert.Equal(t, []string{"TODAY"}, dag.Steps[0].SubDAG.PassEnv.Names)
	})

	t.Run("Disabled", func(t *testing.T) {
		t.Parallel()
		dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: fanout
    call: child
    pass_env: false
`))
		require.NoError(t, err)
		assert.Nil(t, dag.Steps[0].SubDAG.PassEnv)
	})

	t.Run("Parallel", func(t *testing.T) {
		t.Parallel()
		dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: fanout
    action: dag.run
    with:
      dag: child
    pass_env: [TODAY]
    parallel: ${ORGS}
`))
		require.NoError(t, err)
		require.NotNil(t, dag.Steps[0].SubDAG.PassEnv)
		assert.Equal(t, []string{"TODAY"}, dag.Steps[0].SubDAG.PassEnv.Names)
	})

	t.Run("InvalidType", func(t *testing.T) {
		t.Parallel()
		_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: fanout
    call: child
    pass_env: TODAY
`))
		require.Error(t, err)
	})

	t.Run("InvalidName", func(t *testing.T) {
		t.Parallel()
		_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: fanout
    call: child
    pass_env: ["BAD-NAME"]
`))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid environment variable name")
	})

	t.Run("ReservedName", func(t *testing.T) {
		t.Parallel()
		_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: fanout
    call: child
    pass_env: [_DAGU_INTERNAL_STATE]
`))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "reserved")
	})

	t.Run("DeclaredSecret", func(t *testing.T) {
		t.Parallel()
		_, err := LoadYAML(context.Background(), []byte(`
secrets:
  - name: API_TOKEN
    provider: env
    key: SOURCE_TOKEN
steps:
  - id: fanout
    call: child
    pass_env: [API_TOKEN]
`))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "API_TOKEN")
		assert.Contains(t, err.Error(), "secret")
	})

	t.Run("RunManagedName", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{
			"DAG_RUN_WORK_DIR", "DAG_PARAMS_JSON", "PWD",
			"DAGU_OUTPUT_FILE", "DAG_WAITING_STEPS",
			"DAGU_DAG_DEFINITION_ID", "DAGU_PARALLEL_ITEM",
		} {
			_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: fanout
    call: child
    pass_env: [`+name+`]
`))
			require.Error(t, err, name)
			assert.Contains(t, err.Error(), "managed by Dagu", name)
		}
	})

	t.Run("RequiresSubDAG", func(t *testing.T) {
		t.Parallel()
		_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: hello
    run: echo hi
    pass_env: [TODAY]
`))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "pass_env")
	})

	t.Run("EnqueueRejected", func(t *testing.T) {
		t.Parallel()
		_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: fanout
    action: dag.enqueue
    with:
      dag: child
    pass_env: [TODAY]
`))
		require.Error(t, err)
		assert.Contains(t, err.Error(), "pass_env is not supported for dag.enqueue")
	})

	t.Run("EnqueueRejectedDisabled", func(t *testing.T) {
		t.Parallel()
		for _, value := range []string{"false", "[]"} {
			_, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: fanout
    action: dag.enqueue
    with:
      dag: child
    pass_env: `+value+`
`))
			require.Error(t, err, "pass_env: %s", value)
			assert.Contains(t, err.Error(), "pass_env is not supported for dag.enqueue")
		}
	})
}

func TestStepSchemaV2_ActionMCPCall(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: scrape
    action: mcp.call
    with:
      url: https://mcp.example.com/mcp
      tool: scrape
      arguments: {formats: [markdown]}
      headers:
        Authorization: Bearer abc
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)

	step := dag.Steps[0]
	assert.Equal(t, "mcp", step.ExecutorConfig.Type)
	assert.Equal(t, "scrape", step.ExecutorConfig.Config["tool"])
	assert.Equal(t, "https://mcp.example.com/mcp", step.ExecutorConfig.Config["url"])
}

func TestStepSchemaV2_ActionMCPCallSaveBinary(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - action: mcp.call
    with:
      url: https://mcp.example.com/mcp
      tool: screenshot
      save_binary: true
`))
	require.NoError(t, err)
	require.NotNil(t, dag.Artifacts)
	assert.True(t, dag.Artifacts.Enabled)
}

func TestStepSchemaV2_ActionMCPCallRejectsBadConfig(t *testing.T) {
	t.Parallel()

	for name, with := range map[string]string{
		"missing tool": "url: https://x.example/mcp",
		"stdio url":    "url: stdio://x\n      tool: t",
		"credentials":  "url: https://u:p@x.example/mcp\n      tool: t",
	} {
		_, err := LoadYAML(context.Background(), []byte("steps:\n  - action: mcp.call\n    with:\n      "+with+"\n"))
		assert.Error(t, err, name)
	}
}

func TestStepSchemaV2_ActionA2A(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
params:
  - PROMPT: hi
steps:
  - id: send
    action: a2a.send
    with:
      agent_url: ${A2A_URL}
      message: "Diagnose ${params.PROMPT}"
      headers:
        Authorization: Bearer ${A2A_TOKEN}
    output: SEND
  - id: poll
    depends: send
    action: a2a.get_task
    with:
      agent_url: https://agents.example.com/diag
      task_id: ${SEND.task_id}
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 2)
	assert.Equal(t, "a2a", dag.Steps[0].ExecutorConfig.Type)
	assert.Equal(t, "send", dag.Steps[0].Commands[0].Command)
	assert.Equal(t, "get_task", dag.Steps[1].Commands[0].Command)
	assert.Equal(t, "${SEND.task_id}", dag.Steps[1].ExecutorConfig.Config["task_id"])
}

func TestStepSchemaV2_ActionA2ARejectsBadConfig(t *testing.T) {
	t.Parallel()

	for name, step := range map[string]string{
		"missing message": "action: a2a.send\n    with:\n      agent_url: https://x.example/a",
		"http url":        "action: a2a.send\n    with:\n      agent_url: http://x.example/a\n      message: m",
		"userinfo":        "action: a2a.send\n    with:\n      agent_url: https://u:p@x.example/a\n      message: m",
		"unknown key":     "action: a2a.get_task\n    with:\n      agent_url: https://x.example/a\n      task_id: t\n      message: m",
		"missing task":    "action: a2a.get_task\n    with:\n      agent_url: https://x.example/a",
		"query":           "action: a2a.get_task\n    with:\n      agent_url: https://x.example/a?k=v\n      task_id: t",
		"idempotency":     "action: a2a.send\n    with:\n      agent_url: https://x.example/a\n      message: m\n      headers:\n        Idempotency-Key: k",
		"reserved header": "action: a2a.send\n    with:\n      agent_url: https://x.example/a\n      message: m\n      headers:\n        Accept: x",
	} {
		_, err := LoadYAML(context.Background(), []byte("steps:\n  - "+step+"\n"))
		assert.Error(t, err, name)
	}
}

func TestStepSchemaV2_ActionRouterRouteRejectsUnknownWithKey(t *testing.T) {
	t.Parallel()

	dag, err := LoadYAML(context.Background(), []byte(`
steps:
  - id: pick
    action: router.route
    with:
      value: "${STATUS}"
      routes:
        ok: [done]
  - id: done
    run: echo ok
`))
	require.NoError(t, err)
	require.NotNil(t, dag.Steps[0].Router)
	assert.Equal(t, "${STATUS}", dag.Steps[0].Router.Value)
	assert.Equal(t, []ir.RouteEntry{{Pattern: "ok", Targets: []string{"done"}}}, dag.Steps[0].Router.Routes)

	_, err = LoadYAML(context.Background(), []byte(`
steps:
  - id: pick
    action: router.route
    with:
      value: "${STATUS}"
      routes:
        ok: [done]
      defau: done
  - id: done
    run: echo ok
`))
	require.ErrorContains(t, err, `unexpected additional properties ["defau"]`)

	_, err = LoadYAML(context.Background(), []byte(`
steps:
  - id: pick
    action: router.route
    with:
      value: "${STATUS}"
      routes:
        ok: [done]
      route:
        ok: [done]
  - id: done
    run: echo ok
`))
	require.ErrorContains(t, err, `did you mean "routes" instead of "route"?`)

	_, err = LoadYAML(context.Background(), []byte(`
steps:
  - action: router.route
    with:
      routes:
        ok: [done]
`))
	require.ErrorContains(t, err, "with.value is required")

	_, err = LoadYAML(context.Background(), []byte(`
steps:
  - action: router.route
    with:
      value: "${STATUS}"
`))
	require.ErrorContains(t, err, "with.routes is required")
}
