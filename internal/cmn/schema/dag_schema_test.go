// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package schema

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	// Registers the built-in actions the parser checks steps against.
	_ "github.com/dagucloud/dagu/v3/internal/runtime/builtin"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestDAGSchemaParams(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "StringPositionalParams",
			spec: `
params: first second
steps:
  - run: echo "$1 $2"
`,
		},
		{
			name: "LegacyNamedList",
			spec: `
params:
  - ENVIRONMENT: prod
  - COUNT: 3
steps:
  - run: echo "${ENVIRONMENT} ${COUNT}"
`,
		},
		{
			name: "InlineRichParams",
			spec: `
params:
  - name: region
    type: string
    default: us-east-1
    enum: [us-east-1, us-west-2]
    description: Deployment region
  - name: count
    type: integer
    default: 3
    minimum: 1
    maximum: 10
  - name: debug
    type: boolean
    default: false
steps:
  - run: echo "${region} ${count} ${debug}"
`,
		},
		{
			name: "MixedLegacyAndInline",
			spec: `
params:
  - name: environment
    type: string
    default: staging
    enum: [dev, staging, prod]
  - TAG: latest
steps:
  - run: echo "${environment} ${TAG}"
`,
		},
		{
			name: "ExternalSchemaMode",
			spec: `
params:
  schema: ./params.schema.json
  values:
    batch_size: 25
    environment: staging
steps:
  - run: echo done
`,
		},
		{
			name: "TopLevelInlineSchemaMode",
			spec: `
params:
  type: object
  properties:
    batch_size:
      type: integer
    debug:
      type: boolean
  additionalProperties: false
steps:
  - run: echo done
`,
		},
		{
			name: "RejectTopLevelInlineSchemaWithPropertiesArray",
			spec: `
params:
  type: object
  properties:
    - name: region
      type: string
  required: [region]
steps:
  - run: echo done
`,
			wantErr: "params",
		},
		{
			name: "ExternalInlineSchemaMode",
			spec: `
params:
  schema:
    type: object
    properties:
      batch_size:
        type: integer
  values:
    batch_size: 25
steps:
  - run: echo done
`,
		},
		{
			name: "ExternalBooleanSchemaModeWithValues",
			spec: `
params:
  schema: true
  values:
    batch_size: 25
steps:
  - run: echo done
`,
		},
		{
			name: "RejectCamelCaseInlineField",
			spec: `
params:
  - name: namespace_name
    type: string
    minLength: 3
steps:
  - run: echo "${namespace_name}"
`,
			wantErr: "params",
		},
		{
			name: "RejectLegacyNestedMapInlineEntry",
			spec: `
params:
  - namespace_name:
      type: string
      default: demo
steps:
  - run: echo hi
`,
			wantErr: "params",
		},
		{
			name: "RejectNameOnlyRichEntry",
			spec: `
params:
  - name: foo
steps:
  - run: echo "${foo}"
`,
			wantErr: "params",
		},
		{
			name: "LegacyMapAllowsSchemaKey",
			spec: `
params:
  schema: prod
  region: us
steps:
  - run: echo "${schema} ${region}"
`,
		},
		{
			name: "LegacyMapAllowsPropertiesObjectWithoutTypeObject",
			spec: `
params:
  properties:
    foo: bar
  region: us
steps:
  - run: echo "${region}"
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaSecrets(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "ProviderAndKey",
			spec: `
secrets:
  - name: DB_PASSWORD
    provider: env
    key: DB_PASSWORD
steps:
  - run: echo done
`,
		},
		{
			name: "RegistryRef",
			spec: `
secrets:
  - name: DB_PASSWORD
    ref: prod/db-password
steps:
  - run: echo done
`,
		},
		{
			name: "RejectRefAndProviderKey",
			spec: `
secrets:
  - name: DB_PASSWORD
    ref: prod/db-password
    provider: env
    key: DB_PASSWORD
steps:
  - run: echo done
`,
			wantErr: "secrets",
		},
		{
			name: "RejectOptionsWithRegistryRef",
			spec: `
secrets:
  - name: DB_PASSWORD
    ref: prod/db-password
    options:
      region: us-east-1
steps:
  - run: echo done
`,
			wantErr: "secrets",
		},
		{
			name: "RejectDaguPrefixedName",
			spec: `
secrets:
  - name: DAGU_TOKEN
    provider: env
    key: TOKEN
steps:
  - run: echo done
`,
			wantErr: "secrets",
		},
		{
			name: "StepList",
			spec: `
secrets:
  - name: GIT_TOKEN
    ref: prod/git-token
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: git push origin HEAD
`,
		},
		{
			name: "RejectStepListNotAList",
			spec: `
secrets:
  - name: GIT_TOKEN
    ref: prod/git-token
steps:
  - id: push
    secrets: GIT_TOKEN
    run: git push origin HEAD
`,
			wantErr: "steps",
		},
		{
			name: "RejectInvalidRegistryRef",
			spec: `
secrets:
  - name: DB_PASSWORD
    ref: Prod/db_password
steps:
  - run: echo done
`,
			wantErr: "secrets",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaStepOutputObject(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "LiteralObjectValue",
			spec: `
steps:
  - run: echo hi
    output:
      meta:
        version: v1.2.3
`,
		},
		{
			name: "StructuredSourceEntry",
			spec: `
steps:
  - run: echo hi
    output:
      version:
        from: stdout
        decode: json
        select: .version
`,
		},
		{
			name: "RejectInvalidStructuredSource",
			spec: `
steps:
  - run: echo hi
    output:
      version:
        from: network
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectFileSourceWithoutPath",
			spec: `
steps:
  - run: echo hi
    output:
      version:
        from: file
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectInvalidDecode",
			spec: `
steps:
  - run: echo hi
    output:
      version:
        from: stdout
        decode: xml
`,
			wantErr: "did not validate",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaStepV2(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "Run",
			spec: `
steps:
  - run: echo ok
    with:
      shell: bash -e
      shell_args: [-c]
`,
		},
		{
			name: "ActionMCPCall",
			spec: `
steps:
  - action: mcp.call
    with:
      url: https://mcp.example.com/mcp
      tool: scrape
      arguments: {formats: [markdown]}
      headers:
        Authorization: Bearer ${TOKEN}
      save_binary: true
`,
		},
		{
			name: "ActionMCPCallReferences",
			spec: `
steps:
  - action: mcp.call
    with:
      url: ${MCP_URL}
      tool: scrape
      arguments: ${params.args}
`,
		},
		{
			name: "ActionHTTPRequestConnection",
			spec: `
steps:
  - action: http.request
    with:
      connection: ops-mail
      method: GET
      url: https://gmail.googleapis.com/gmail/v1/users/me/messages
`,
		},
		{
			name: "RejectActionHTTPRequestConnectionDebug",
			spec: `
steps:
  - action: http.request
    with:
      connection: ops-mail
      method: GET
      url: https://gmail.googleapis.com/gmail/v1/users/me/messages
      debug: true
`,
			wantErr: "did not validate",
		},
		{
			// A run checks the connection before any value is evaluated.
			name: "RejectActionHTTPRequestConnectionReference",
			spec: `
steps:
  - action: http.request
    with:
      connection: ${CONNECTION}
      method: GET
      url: https://api.example.com/items
`,
			wantErr: "did not validate",
		},
		{
			name: "ActionMCPCallConnection",
			spec: `
steps:
  - action: mcp.call
    with:
      connection: work-google
      server: gmail
      tool: search_threads
`,
		},
		{
			name: "RejectActionMCPCallWithoutURLOrConnection",
			spec: `
steps:
  - action: mcp.call
    with:
      tool: scrape
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionMCPCallServerWithoutConnection",
			spec: `
steps:
  - action: mcp.call
    with:
      url: https://mcp.example.com/mcp
      server: gmail
      tool: scrape
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionMCPCallMissingTool",
			spec: `
steps:
  - action: mcp.call
    with:
      url: https://mcp.example.com/mcp
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionMCPCallUnknownField",
			spec: `
steps:
  - action: mcp.call
    with:
      url: https://mcp.example.com/mcp
      tool: scrape
      transport: stdio
`,
			wantErr: "did not validate",
		},
		{
			name: "ActionA2ASendReferences",
			spec: `
steps:
  - action: a2a.send
    with:
      agent_url: ${A2A_URL}
      message: "Diagnose ${params.PROMPT}"
      headers:
        Authorization: Bearer ${A2A_TOKEN}
      return_immediately: true
`,
		},
		{
			name: "ActionA2AGetTask",
			spec: `
steps:
  - action: a2a.get_task
    with:
      agent_url: https://agents.example.com/diag
      task_id: ${SEND.task_id}
      history_length: 5
`,
		},
		{
			name: "RejectActionA2ASendUnknownField",
			spec: `
steps:
  - action: a2a.send
    with:
      agent_url: https://agents.example.com/diag
      message: hi
      task_id: t1
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionA2AGetTaskUnknownField",
			spec: `
steps:
  - action: a2a.get_task
    with:
      agent_url: https://agents.example.com/diag
      task_id: t1
      message: hi
`,
			wantErr: "did not validate",
		},
		{
			name: "ActionA2ASendMessageID",
			spec: `
steps:
  - action: a2a.send
    with:
      agent_url: https://agents.example.com/diag
      message: hi
      message_id: ${DAG_RUN_ID}-delegate
`,
		},
		{
			name: "RejectActionA2ASendEmptyMessageID",
			spec: `
steps:
  - action: a2a.send
    with:
      agent_url: https://agents.example.com/diag
      message: hi
      message_id: ""
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionA2ASendLongMessageID",
			spec: `
steps:
  - action: a2a.send
    with:
      agent_url: https://agents.example.com/diag
      message: hi
      message_id: "xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx"
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionA2ASendControlMessageID",
			spec: `
steps:
  - action: a2a.send
    with:
      agent_url: https://agents.example.com/diag
      message: hi
      message_id: "a\u0001b"
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionA2AQueryInURL",
			spec: `
steps:
  - action: a2a.get_task
    with:
      agent_url: https://agents.example.com/diag?api_key=abc
      task_id: t1
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionA2AHTTPURL",
			spec: `
steps:
  - action: a2a.get_task
    with:
      agent_url: http://agents.example.com/diag
      task_id: t1
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionA2AUserinfoURL",
			spec: `
steps:
  - action: a2a.send
    with:
      agent_url: https://user:pw@agents.example.com/diag
      message: hi
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionA2AIdempotencyHeader",
			spec: `
steps:
  - action: a2a.send
    with:
      agent_url: https://agents.example.com/diag
      message: hi
      headers:
        X-Idempotency-Key: k1
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionA2AReservedHeader",
			spec: `
steps:
  - action: a2a.send
    with:
      agent_url: https://agents.example.com/diag
      message: hi
      headers:
        content-type: text/plain
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionA2AGetTaskMissingTask",
			spec: `
steps:
  - action: a2a.get_task
    with:
      agent_url: https://agents.example.com/diag
`,
			wantErr: "did not validate",
		},
		{
			name: "ActionDagRunParallel",
			spec: `
steps:
  - action: dag.run
    parallel:
      items: [a, b]
    with:
      dag: child
      params:
        item: ${ITEM}
`,
		},
		{
			name: "CustomAction",
			spec: `
actions:
  slack.notify:
    input_schema:
      type: object
      properties:
        text:
          type: string
    output_schema:
      type: object
      properties:
        ok:
          type: boolean
    template:
      action: http.request
      with:
        method: POST
        url: ${SLACK_WEBHOOK_URL}
steps:
  - action: slack.notify
    with:
      text: hello
`,
		},
		{
			name: "FileActions",
			spec: `
steps:
  - action: file.write
    with:
      path: out/data.txt
      content: hello
      create_dirs: true
  - action: file.copy
    with:
      source: out/data.txt
      destination: out/copy.txt
  - action: file.list
    with:
      path: out
      recursive: true
      pattern: "**/*.txt"
`,
		},
		{
			name: "DataConvertAction",
			spec: `
steps:
  - action: data.convert
    with:
      from: csv
      to: json
      data: |
        name,age
        Alice,30
`,
		},
		{
			name: "DataPickAction",
			spec: `
steps:
  - action: data.pick
    with:
      from: yaml
      select: .spec.containers[0].image
      raw: true
      data:
        spec:
          containers:
            - image: nginx:1.27
`,
		},
		{
			name: "TemplateRenderLiteral",
			spec: `
steps:
  - action: template.render
    with:
      template: "Hello, {{ .name }}!"
      data:
        name: Alice
      output: hello.txt
`,
		},
		{
			name: "TemplateRenderReference",
			spec: `
steps:
  - action: template.render
    with:
      template_ref: ${env.TEMPLATE}
      data:
        name: Alice
`,
		},
		{
			name: "TemplateRenderOutputPart",
			spec: `
steps:
  - action: template.render
    with:
      template_ref: ${steps.fetch.outputs.meta.templates[0]}
`,
		},
		{
			name: "RejectTemplateRenderMissingSource",
			spec: `
steps:
  - action: template.render
    with:
      data:
        name: Alice
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectTemplateRenderBothSources",
			spec: `
steps:
  - action: template.render
    with:
      template: "Hello"
      template_ref: ${env.TEMPLATE}
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectTemplateRenderUnknownField",
			spec: `
steps:
  - action: template.render
    with:
      template: "Hello, {{ .name }}!"
      datas:
        name: Alice
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectTemplateRenderBareReference",
			spec: `
steps:
  - action: template.render
    with:
      template_ref: TEMPLATE
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectTemplateRenderUnknownContextReference",
			spec: `
steps:
  - action: template.render
    with:
      template_ref: ${context.unknown.value}
`,
			wantErr: "did not validate",
		},
		{
			name: "ArtifactActions",
			spec: `
steps:
  - run: ./generate-report
    stdout:
      artifact: reports/report.md
    stderr:
      artifact: reports/report.err
  - action: artifact.write
    with:
      path: reports/summary.md
      content: hello
  - action: artifact.read
    with:
      path: reports/summary.md
  - action: artifact.list
    with:
      path: reports
      recursive: true
      pattern: "**/*.md"
  - action: artifact.list
`,
		},
		{
			name: "OutputsActions",
			spec: `
steps:
  - run: printf '{"id":"msg-123"}'
    stdout:
      outputs:
        fields:
          messageId:
            decode: json
            select: .id
          status:
            value: sent
  - action: outputs.write
    with:
      values:
        messageId: msg-123
        accepted: true
`,
		},
		{
			name: "StateActions",
			spec: `
steps:
  - action: state.set
    with:
      key: cursors/api
      value:
        last_id: 123
  - action: state.get
    with:
      key: cursors/api
  - action: state.diff
    with:
      key: snapshots/api
      value:
        count: 10
  - action: state.list
    with:
      prefix: cursors/
  - action: state.delete
    with:
      key: cursors/api
`,
		},
		{
			name: "RejectStateGetMissingKey",
			spec: `
steps:
  - action: state.get
    with:
      default: null
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectStateSetMissingValue",
			spec: `
steps:
  - action: state.set
    with:
      key: cursors/api
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectStateDiffMissingKey",
			spec: `
steps:
  - action: state.diff
    with:
      value:
        last_id: 123
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectStateDeleteMissingKey",
			spec: `
steps:
  - action: state.delete
    with: {}
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectStateCustomScopeMissingStore",
			spec: `
steps:
  - action: state.get
    with:
      scope: custom
      key: cursor
`,
			wantErr: "did not validate",
		},
		{
			name: "StateCustomScopeStore",
			spec: `
steps:
  - action: state.get
    with:
      scope: custom
      store: orders
      key: cursor
`,
		},
		{
			name: "StateCustomScopeDeprecatedNamespace",
			spec: `
steps:
  - action: state.get
    with:
      scope: custom
      namespace: orders
      key: cursor
`,
		},
		{
			name: "RejectStateStoreAndNamespace",
			spec: `
steps:
  - action: state.get
    with:
      store: orders
      namespace: orders
      key: cursor
`,
			wantErr: "did not validate",
		},
		{
			name: "LegacyFileTypeConfig",
			spec: `
steps:
  - type: file
    command: stat
    config:
      path: out/data.txt
`,
		},
		{
			name: "WaitActions",
			spec: `
steps:
  - action: wait.duration
    with:
      duration: 10s
  - action: wait.until
    with:
      until: "2026-01-02T03:04:05Z"
      offset: 5m
      timezone: Europe/London
      if_past: window
      window: 10m
  - action: wait.file
    with:
      path: out/ready.flag
      state: exists
      poll_interval: 2s
  - action: wait.http
    with:
      url: https://example.com/health
      status: 204
      request_timeout: 10s
      skip_tls_verify: true
`,
		},
		{
			name: "WaitActionsReferenceIfPast",
			spec: `
steps:
  - action: wait.until
    with:
      until: "09:00"
      offset: ${params.offset}
      timezone: ${params.zone}
      if_past: ${params.on_past}
      window: ${params.grace}
`,
		},
		{
			name: "RejectWaitActionUnknownConfigField",
			spec: `
steps:
  - action: wait.duration
    with:
      duration: 10s
      seconds: 10
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectWaitUntilUnknownIfPast",
			spec: `
steps:
  - action: wait.until
    with:
      until: "09:00"
      if_past: retry
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectFileActionUnknownConfigField",
			spec: `
steps:
  - action: file.delete
    with:
      path: out/data.txt
      dryrun: true
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectLegacyFileTypeUnknownConfigField",
			spec: `
steps:
  - type: file
    command: delete
    config:
      path: out/data.txt
      dryrun: true
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectRunAndAction",
			spec: `
steps:
  - run: echo ok
    action: log.write
    with:
      message: ok
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectRunAndCommand",
			spec: `
steps:
  - run: echo ok
    command: echo legacy
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectRunAndExec",
			spec: `
steps:
  - run: echo ok
    exec:
      command: /bin/echo
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectRunAndShellArgs",
			spec: `
steps:
  - run: echo ok
    shell_args: [-c]
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionAndCommand",
			spec: `
steps:
  - action: log.write
    command: echo legacy
    with:
      message: ok
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionAndCall",
			spec: `
steps:
  - action: log.write
    call: child
    with:
      message: ok
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionAndScript",
			spec: `
steps:
  - action: log.write
    script: echo legacy
    with:
      message: ok
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionExecMissingCommand",
			spec: `
steps:
  - action: exec
    with:
      args: [hello]
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionJQFilterDataAndInput",
			spec: `
steps:
  - action: jq.filter
    with:
      filter: .name
      data:
        name: Alice
      input: input.json
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectActionNoopWithConfig",
			spec: `
steps:
  - action: noop
    with:
      message: ignored
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectFileActionUnknownConfig",
			spec: `
steps:
  - action: file.read
    with:
      path: out/data.txt
      unexpected: true
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectDataConvertUnknownConfig",
			spec: `
steps:
  - action: data.convert
    with:
      from: csv
      to: json
      data: "name\nAlice\n"
      unexpected: true
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectDataPickMissingSelect",
			spec: `
steps:
  - action: data.pick
    with:
      from: yaml
      data:
        name: Alice
`,
			wantErr: "did not validate",
		},
		{
			name: "RejectCustomActionTemplateLegacyExecutionField",
			spec: `
actions:
  bad.notify:
    input_schema:
      type: object
    template:
      action: log.write
      command: echo legacy
      with:
        message: ok
steps:
  - action: bad.notify
`,
			wantErr: "not: validated against",
		},
		{
			name: "RetryPolicyOnTimeout",
			spec: `
steps:
  - run: ./publish.sh
    timeout_sec: 300
    retry_policy: {limit: 3, interval_sec: 60, on_timeout: true}
`,
		},
		{
			name: "RejectRetryPolicyOnTimeoutString",
			spec: `
steps:
  - run: ./publish.sh
    retry_policy: {limit: 3, interval_sec: 60, on_timeout: "yes"}
`,
			wantErr: "did not validate",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaHumanTask(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name  string
		spec  string
		valid bool
	}{
		{
			name: "AcknowledgementOnly",
			spec: `
steps:
  - id: acknowledge
    action: human.task
    with:
      prompt: Confirm the maintenance notice was read
`,
			valid: true,
		},
		{
			name: "FlatScalarForm",
			spec: `
steps:
  - id: review
    action: human.task
    with:
      prompt: Review the deployment request
      form:
        type: object
        properties:
          retries:
            type: integer
            default: 0
            minimum: 0
            maximum: 5
          confirmed:
            type: boolean
            default: false
          decision:
            oneOf:
              - type: string
                const: approve
                title: Approve
              - const: reject
                title: Reject
        required: [decision]
`,
			valid: true,
		},
		{
			name: "MissingID",
			spec: `
steps:
  - action: human.task
    with:
      prompt: Review
`,
		},
		{
			name: "RejectNestedProperty",
			spec: `
steps:
  - id: review
    action: human.task
    with:
      prompt: Review
      form:
        type: object
        properties:
          nested:
            type: object
`,
		},
		{
			name: "ArtifactsList",
			spec: `
steps:
  - id: review
    action: human.task
    with:
      prompt: Review the generated reports
      artifacts:
        - changes.diff
        - reports/test-report.html
`,
			valid: true,
		},
		{
			name: "RejectArtifactsNonString",
			spec: `
steps:
  - id: review
    action: human.task
    with:
      prompt: Review
      artifacts:
        - changes.diff
        - 1
`,
		},
		{
			name: "RejectAbsoluteArtifactPath",
			spec: `
steps:
  - id: review
    action: human.task
    with:
      prompt: Review
      artifacts:
        - /etc/passwd
`,
		},
		{
			name: "RejectArtifactParentSegment",
			spec: `
steps:
  - id: review
    action: human.task
    with:
      prompt: Review
      artifacts:
        - reports/../../secret
`,
		},
		{
			name: "AllowsUnresolvedReferenceArtifact",
			spec: `
steps:
  - id: review
    action: human.task
    with:
      prompt: Review
      artifacts:
        - "${params.OUT}/report.html"
`,
			valid: true,
		},
		{
			name: "RejectArtifactsDuplicate",
			spec: `
steps:
  - id: review
    action: human.task
    with:
      prompt: Review
      artifacts:
        - changes.diff
        - changes.diff
`,
		},
		{
			name: "PushBackWithFeedbackForm",
			spec: `
steps:
  - id: implement
    run: echo implement
  - id: review
    depends: implement
    action: human.task
    with:
      prompt: Review
      push_back:
        rewind_to: implement
        form:
          type: object
          required: [feedback]
          properties:
            feedback:
              type: string
`,
			valid: true,
		},
		{
			name: "PushBackWithoutForm",
			spec: `
steps:
  - id: implement
    run: echo implement
  - id: review
    depends: implement
    action: human.task
    with:
      prompt: Review
      push_back:
        rewind_to: implement
`,
			valid: true,
		},
		{
			name: "PushBackRequiresRewindTo",
			spec: `
steps:
  - id: review
    action: human.task
    with:
      prompt: Review
      push_back: {}
`,
		},
		{
			name: "PushBackRejectsUnknownField",
			spec: `
steps:
  - id: review
    action: human.task
    with:
      prompt: Review
      push_back:
        rewind_to: implement
        limit: 3
`,
		},
		{
			name: "PushBackFormRejectsAdditionalProperties",
			spec: `
steps:
  - id: review
    action: human.task
    with:
      prompt: Review
      push_back:
        rewind_to: implement
        form:
          type: object
          additionalProperties: true
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.valid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}

func TestDAGSchemaSchedule(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "TypedCronStart",
			spec: `
schedule:
  - kind: cron
    expression: "0 * * * *"
steps:
  - run: echo hi
`,
		},
		{
			name: "TypedOneOffStart",
			spec: `
schedule:
  start:
    kind: at
    at: "2026-03-29T02:10:00+01:00"
steps:
  - run: echo hi
`,
		},
		{
			name: "ExpressionWithProfile",
			spec: `
schedule:
  - expression: "*/20 * * * *"
    profile: prod
steps:
  - run: echo hi
`,
		},
		{
			name: "ProfileScopedControlSchedules",
			spec: `
schedule:
  start:
    - expression: "*/20 * * * *"
      profile: dev
    - at: "2026-03-29T02:10:00+01:00"
      profile: prod
  stop:
    expression: "0 18 * * *"
    profile: dev
  restart:
    - expression: "0 12 * * *"
      profile: prod
steps:
  - run: echo hi
`,
		},
		{
			name: "BusinessDayCalendar",
			spec: `
calendar: jp-banking
schedule:
  - "0 18 * * *"
  - expression: "0 23 * * *"
    calendar: weekdays
    business_days: [3, -1]
  - expression: "0 3 * * *"
    calendar: none
steps:
  - run: echo hi
`,
		},
		{
			name: "RejectCalendarOnStopSchedule",
			spec: `
schedule:
  stop:
    expression: "0 18 * * *"
    calendar: jp-banking
steps:
  - run: echo hi
`,
			wantErr: "schedule",
		},
		{
			name: "RejectBusinessDayZero",
			spec: `
schedule:
  - expression: "0 18 * * *"
    calendar: weekdays
    business_days: [0]
steps:
  - run: echo hi
`,
			wantErr: "schedule",
		},
		{
			name: "RejectTypedCronWithoutExpression",
			spec: `
schedule:
  - kind: cron
steps:
  - run: echo hi
`,
			wantErr: "schedule",
		},
		{
			name: "RejectTypedAtWithoutTimestamp",
			spec: `
schedule:
  - kind: at
steps:
  - run: echo hi
`,
			wantErr: "schedule",
		},
		{
			name: "RejectTypedStartWithBothFields",
			spec: `
schedule:
  start:
    kind: cron
    expression: "0 * * * *"
    at: "2026-03-29T02:10:00+01:00"
steps:
  - run: echo hi
`,
			wantErr: "schedule",
		},
		{
			name: "RejectTypedStopWithoutExpression",
			spec: `
schedule:
  stop:
    kind: cron
steps:
  - run: echo hi
`,
			wantErr: "schedule",
		},
		{
			name: "RejectCronAlias",
			spec: `
schedule:
  - cron: "0 * * * *"
steps:
  - run: echo hi
`,
			wantErr: "schedule",
		},
		{
			name: "RejectProfileOnlySchedule",
			spec: `
schedule:
  - profile: prod
steps:
  - run: echo hi
`,
			wantErr: "schedule",
		},
		{
			name: "RejectInvalidScheduleProfileName",
			spec: `
schedule:
  - expression: "0 * * * *"
    profile: Prod
steps:
  - run: echo hi
`,
			wantErr: "schedule",
		},
		{
			name: "RejectScheduleProfileWithoutEntries",
			spec: `
schedule:
  profile: prod
steps:
  - run: echo hi
`,
			wantErr: "schedule",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaRootRetryPolicy(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "NumericValues",
			spec: `
name: retryable-dag
retry_policy:
  limit: 3
  interval_sec: 10
  backoff: 2.0
  max_interval_sec: 60
steps:
  - run: echo hi
`,
		},
		{
			name: "NumericStringsAndBooleanBackoff",
			spec: `
name: retryable-dag
retry_policy:
  limit: "03"
  interval_sec: "10"
  backoff: false
  max_interval_sec: "60"
steps:
  - run: echo hi
`,
		},
		{
			name: "LimitZero",
			spec: `
name: retryable-dag
retry_policy:
  limit: 0
steps:
  - run: echo hi
`,
		},
		{
			name: "StringLimitZero",
			spec: `
name: retryable-dag
retry_policy:
  limit: "0"
steps:
  - run: echo hi
`,
		},
		{
			name: "RejectsMissingLimit",
			spec: `
name: retryable-dag
retry_policy:
  interval_sec: 10
steps:
  - run: echo hi
`,
			wantErr: "retry_policy",
		},
		{
			name: "RejectsNonNumericStringLimit",
			spec: `
name: retryable-dag
retry_policy:
  limit: three
  interval_sec: 10
steps:
  - run: echo hi
`,
			wantErr: "retry_policy",
		},
		{
			name: "RejectsNegativeLimit",
			spec: `
name: retryable-dag
retry_policy:
  limit: -1
steps:
  - run: echo hi
`,
			wantErr: "retry_policy",
		},
		{
			name: "RejectsNegativeStringLimit",
			spec: `
name: retryable-dag
retry_policy:
  limit: "-1"
steps:
  - run: echo hi
`,
			wantErr: "retry_policy",
		},
		{
			name: "RejectsNonNumericStringInterval",
			spec: `
name: retryable-dag
retry_policy:
  limit: 3
  interval_sec: later
steps:
  - run: echo hi
`,
			wantErr: "retry_policy",
		},
		{
			name: "RejectsZeroInterval",
			spec: `
name: retryable-dag
retry_policy:
  limit: 1
  interval_sec: 0
steps:
  - run: echo hi
`,
			wantErr: "retry_policy",
		},
		{
			name: "RejectsZeroMaxInterval",
			spec: `
name: retryable-dag
retry_policy:
  limit: 1
  max_interval_sec: 0
steps:
  - run: echo hi
`,
			wantErr: "retry_policy",
		},
		{
			name: "RejectsBackoffOnePointZero",
			spec: `
name: retryable-dag
retry_policy:
  limit: 3
  interval_sec: 10
  backoff: 1.0
steps:
  - run: echo hi
`,
			wantErr: "retry_policy",
		},
		{
			name: "RejectsUnknownRetryField",
			spec: `
name: retryable-dag
retry_policy:
  limit: 3
  unknown_retry_field: 10
steps:
  - run: echo hi
`,
			wantErr: "retry_policy",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaRootRetryPolicyRejectsExitCode(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	doc := mustParseYAMLDocument(t, `
name: retryable-dag
retry_policy:
  limit: 3
  interval_sec: 10
  exit_code: [1]
steps:
  - run: echo hi
`)

	err := resolved.Validate(doc)
	require.Error(t, err)
	require.Contains(t, err.Error(), "retry_policy")
}

// The loader reads restart_policy case-insensitively, so the schema accepts
// what the loader accepts.
func TestDAGSchemaRestartPolicy(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	for value, valid := range map[string]bool{
		`always`:             true,
		`Always`:             true,
		`" UNLESS-STOPPED "`: true,
		`"no"`:               true,
		`""`:                 true,
		`sometimes`:          false,
		`on-failure`:         false,
	} {
		t.Run(value, func(t *testing.T) {
			t.Parallel()
			doc := mustParseYAMLDocument(t, "restart_policy: "+value+"\nrestart_wait_sec: 5\nsteps:\n  - run: echo hi\n")
			err := resolved.Validate(doc)
			if valid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), "restart_policy")
		})
	}
}

func TestDAGSchemaResources(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "ValidLimits",
			spec: `
name: limited-dag
resources:
  limits:
    cpu: "500m"
    memory: "512Mi"
steps:
  - run: echo hi
`,
		},
		{
			name: "RejectsInvalidCPU",
			spec: `
name: limited-dag
resources:
  limits:
    cpu: nope
steps:
  - run: echo hi
`,
			wantErr: "resources",
		},
		{
			name: "RejectsSubMilliCPU",
			spec: `
name: limited-dag
resources:
  limits:
    cpu: "0.0005"
steps:
  - run: echo hi
`,
			wantErr: "resources",
		},
		{
			name: "RejectsFractionalMillicores",
			spec: `
name: limited-dag
resources:
  limits:
    cpu: "0.5m"
steps:
  - run: echo hi
`,
			wantErr: "resources",
		},
		{
			name: "RejectsInvalidMemory",
			spec: `
name: limited-dag
resources:
  limits:
    memory: nope
steps:
  - run: echo hi
`,
			wantErr: "resources",
		},
		{
			name: "RejectsUnknownLimitField",
			spec: `
name: limited-dag
resources:
  limits:
    gpu: "1"
steps:
  - run: echo hi
`,
			wantErr: "resources",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaStepRetryPolicyRejectsUnknownField(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	doc := mustParseYAMLDocument(t, `
steps:
  - run: echo hi
    retry_policy:
      limit: 1
      interval_sec: 5
      unknown_retry_field: 2
`)

	err := resolved.Validate(doc)
	require.Error(t, err)
	require.Contains(t, err.Error(), "steps")
}

func TestDAGSchemaStepFailOn(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name  string
		spec  string
		valid bool
	}{
		{
			name: "Command",
			spec: `
steps:
  - run: echo hi
    fail_on:
      exit_code: 0
      output: ["re:^ERROR"]
`,
			valid: true,
		},
		{
			name: "NonZeroExitCode",
			spec: `
steps:
  - run: echo hi
    fail_on:
      exit_code: 1
`,
		},
		{
			name: "ParallelExitCode",
			spec: `
steps:
  - action: dag.run
    with:
      dag: child
    parallel:
      items: [a]
    fail_on:
      exit_code: 0
`,
			valid: true,
		},
		{
			name: "ParallelOutput",
			spec: `
steps:
  - action: dag.run
    with:
      dag: child
    parallel:
      items: [a]
    fail_on:
      output: failed
`,
		},
		{
			name: "NodesDAGRunExitCode",
			spec: `
steps:
  - action: dag.run
    with:
      dag: child
    nodes: web
    fail_on:
      exit_code: 0
`,
			valid: true,
		},
		{
			name: "NodesDAGRunOutput",
			spec: `
steps:
  - action: dag.run
    with:
      dag: child
    nodes: web
    fail_on:
      output: failed
`,
		},
		{
			name: "NodesCommandOutput",
			spec: `
steps:
  - run: echo hi
    nodes: web
    fail_on:
      output: failed
`,
			valid: true,
		},
		{
			name: "ForeachOutput",
			spec: `
type: graph
steps:
  - id: each
    foreach:
      items: [a]
      steps:
        - id: show
          run: echo ok
    fail_on:
      output: failed
`,
		},
		{
			name: "HumanTask",
			spec: `
steps:
  - id: review
    action: human.task
    fail_on:
      exit_code: 0
    with:
      prompt: Review
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := resolved.Validate(mustParseYAMLDocument(t, tt.spec))
			if tt.valid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}

func TestDAGSchemaStepWithFieldAndConfigAlias(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "CanonicalWith",
			spec: `
steps:
  - action: http.request
    with:
      method: GET
      url: https://example.com
      timeout: 30
`,
		},
		{
			name: "LegacyConfigAlias",
			spec: `
steps:
  - type: http
    command: GET https://example.com
    config:
      timeout: 30
`,
		},
		{
			name: "RejectBothWithAndConfig",
			spec: `
steps:
  - type: http
    command: GET https://example.com
    with:
      timeout: 30
    config:
      timeout: 60
`,
			wantErr: "steps",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaLogStepRequiresMessage(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "CanonicalWith",
			spec: `
steps:
  - action: log.write
    with:
      message: hello
`,
		},
		{
			name: "LegacyConfigAlias",
			spec: `
steps:
  - type: log
    config:
      message: hello
`,
		},
		{
			name: "RejectMissingWithOrConfig",
			spec: `
steps:
  - action: log.write
`,
			wantErr: "steps",
		},
		{
			name: "RejectMissingMessage",
			spec: `
steps:
  - action: log.write
    with: {}
`,
			wantErr: "steps",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaFileExecutorObjectRejectsUnknownConfig(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchemaDefinition(t, "executorObject")

	require.NoError(t, resolved.Validate(map[string]any{
		"type": "file",
		"config": map[string]any{
			"path": "data.txt",
		},
	}))

	err := resolved.Validate(map[string]any{
		"type": "file",
		"config": map[string]any{
			"path":   "data.txt",
			"dryrun": true,
		},
	})
	require.Error(t, err)
	require.Contains(t, err.Error(), "dryrun")
}

func TestDAGSchemaLogExecutorObjectRequiresMessage(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchemaDefinition(t, "executorObject")

	tests := []struct {
		name    string
		value   map[string]any
		wantErr string
	}{
		{
			name: "Valid",
			value: map[string]any{
				"type": "log",
				"config": map[string]any{
					"message": "hello",
				},
			},
		},
		{
			name: "RejectMissingConfig",
			value: map[string]any{
				"type": "log",
			},
			wantErr: "config",
		},
		{
			name: "RejectMissingMessage",
			value: map[string]any{
				"type":   "log",
				"config": map[string]any{},
			},
			wantErr: "message",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := resolved.Validate(tt.value)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaSSHExecutorPort(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	doc := mustParseYAMLDocument(t, `
steps:
  - action: ssh.run
    with:
      command: hostname
      host: example.com
      user: deploy
      port: 22
`)

	require.NoError(t, resolved.Validate(doc))
}

func TestDAGSchemaSFTPExecutor(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	sftpConfigSchema := mustResolveDAGSchemaDefinition(t, "sftpExecutorConfig")

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "WithConfig",
			spec: `
steps:
  - action: sftp.upload
    with:
      host: example.com
      user: deploy
      port: "22"
      source: ./backup.tar.gz
      destination: /srv/backups/backup.tar.gz
`,
		},
		{
			name: "NumericPorts",
			spec: `
steps:
  - action: sftp.upload
    with:
      host: example.com
      user: deploy
      port: 22
      source: ./backup.tar.gz
      destination: /srv/backups/backup.tar.gz
      bastion:
        host: bastion.example.com
        user: deploy
        port: 2222
`,
		},
		{
			name: "LegacyConfigAlias",
			spec: `
steps:
  - type: sftp
    config:
      host: example.com
      source: /srv/backups/backup.tar.gz
      destination: ./backup.tar.gz
      direction: download
`,
		},
		{
			name: "RejectInvalidDirection",
			spec: `
steps:
  - action: sftp.upload
    with:
      host: example.com
      user: deploy
      port: "22"
      source: ./backup.tar.gz
      destination: /srv/backups/backup.tar.gz
      direction: sync
`,
			wantErr: "direction",
		},
		{
			name: "RejectEmptySource",
			spec: `
steps:
  - action: sftp.upload
    with:
      host: example.com
      user: deploy
      port: "22"
      source: ""
      destination: /srv/backups/backup.tar.gz
`,
			wantErr: "source",
		},
		{
			name: "RejectUnknownConfigField",
			spec: `
steps:
  - action: sftp.upload
    with:
      host: example.com
      user: deploy
      port: "22"
      source: ./backup.tar.gz
      destination: /srv/backups/backup.tar.gz
      unknown_field: true
`,
			wantErr: "unknown_field",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)

			configErr := sftpConfigSchema.Validate(firstStepConfig(t, doc))
			require.Error(t, configErr)
			require.Contains(t, configErr.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaKubernetes(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "RootDefaultsAllowOmittedImage",
			spec: `
kubernetes:
  namespace: batch
  service_account: dagu-runner

steps:
  - id: report
    action: k8s.run
    with:
      image: alpine:3.20
      command: echo hello
`,
		},
		{
			name: "StepConfigAllowsImageOmittedWhenRootDefaultsProvideIt",
			spec: `
kubernetes:
  image: alpine:3.20
  namespace: batch

steps:
  - id: report
    action: k8s.run
    with:
      cleanup_policy: keep
      command: echo hello
`,
		},
		{
			name: "StepConfigSupportsKubernetesAlias",
			spec: `
steps:
  - id: report
    action: kubernetes.run
    with:
      image: alpine:3.20
      namespace: batch
      cleanup_policy: keep
      resources:
        requests:
          cpu: "100m"
          memory: "128Mi"
      volumes:
        - name: scratch
          empty_dir:
            size_limit: 256Mi
      volume_mounts:
        - name: scratch
          mount_path: /tmp/work
      command: [sh, -c, "echo hello"]
`,
		},
		{
			name: "SupportsExtendedKubernetesConfig",
			spec: `
kubernetes:
  pod_security_context:
    run_as_non_root: true

steps:
  - id: report
    action: kubernetes.run
    with:
      image: alpine:3.20
      security_context:
        run_as_non_root: true
        capabilities:
          drop: [ALL]
        seccomp_profile:
          type: RuntimeDefault
      pod_security_context:
        fs_group: 2000
        fs_group_change_policy: OnRootMismatch
        sysctls:
          - name: net.ipv4.ip_unprivileged_port_start
            value: "0"
      affinity:
        node_affinity:
          required_during_scheduling_ignored_during_execution:
            node_selector_terms:
              - match_expressions:
                  - key: kubernetes.io/arch
                    operator: In
                    values: [amd64]
        pod_anti_affinity:
          required_during_scheduling_ignored_during_execution:
            - topology_key: kubernetes.io/hostname
              label_selector:
                match_labels:
                  app: dagu
      termination_grace_period_seconds: 30
      priority_class_name: batch-high
      pod_failure_policy:
        rules:
          - action: Count
            on_exit_codes:
              operator: In
              values: [42]
          - action: Ignore
            on_pod_conditions:
              - type: DisruptionTarget
      command: echo hello
`,
		},
		{
			name: "AllowsClearingInheritedExtendedConfig",
			spec: `
kubernetes:
  affinity:
    node_affinity:
      required_during_scheduling_ignored_during_execution:
        node_selector_terms:
          - match_expressions:
              - key: kubernetes.io/arch
                operator: In
                values: [amd64]
  pod_failure_policy:
    rules:
      - action: Count
        on_exit_codes:
          operator: In
          values: [42]

steps:
  - id: report
    action: k8s.run
    with:
      image: alpine:3.20
      affinity: {}
      pod_failure_policy: {}
      command: echo hello
`,
		},
		{
			name: "RejectUnknownRootField",
			spec: `
kubernetes:
  unknown_field: true

steps:
  - id: report
    action: k8s.run
    with:
      image: alpine:3.20
      command: echo hello
`,
			wantErr: "kubernetes",
		},
		{
			name: "RejectInvalidEnvEntry",
			spec: `
steps:
  - id: report
    action: k8s.run
    with:
      image: alpine:3.20
      env:
        - value: missing-name
      command: echo hello
`,
			wantErr: "steps",
		},
		{
			name: "RejectInvalidEnvFromEntry",
			spec: `
steps:
  - id: report
    action: k8s.run
    with:
      image: alpine:3.20
      env_from:
        - prefix: APP_
      command: echo hello
`,
			wantErr: "steps",
		},
		{
			name: "RejectInvalidSeccompLocalhostProfile",
			spec: `
steps:
  - id: report
    action: k8s.run
    with:
      image: alpine:3.20
      security_context:
        seccomp_profile:
          localhost_profile: profiles/custom.json
      command: echo hello
`,
			wantErr: "steps",
		},
		{
			name: "RejectUnsupportedPodFailureAction",
			spec: `
steps:
  - id: report
    action: k8s.run
    with:
      image: alpine:3.20
      pod_failure_policy:
        rules:
          - action: FailIndex
            on_exit_codes:
              operator: In
              values: [42]
      command: echo hello
`,
			wantErr: "steps",
		},
		{
			name: "RejectUnknownStepField",
			spec: `
steps:
  - id: report
    action: kubernetes.run
    with:
      image: alpine:3.20
      unknown_field: true
      command: echo hello
`,
			wantErr: "steps",
		},
		{
			name: "RejectMultipleVolumeSources",
			spec: `
steps:
  - id: report
    action: k8s.run
    with:
      image: alpine:3.20
      volumes:
        - name: data
          empty_dir: {}
          secret:
            secret_name: app-secret
      command: echo hello
`,
			wantErr: "steps",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaHarness(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "RootDefaultsAndFallback",
			spec: `
harness:
  provider: claude
  model: sonnet
  bare: true
  fallback:
    - provider: codex
      full-auto: true

steps:
  - run: Write tests

  - action: harness.run
    with:
      prompt: Fix bugs
      model: opus
      effort: high
`,
		},
		{
			name: "CustomNamedProvider",
			spec: `
harnesses:
  gemini:
    binary: gemini
    prefix_args: ["run"]
    prompt_mode: flag
    prompt_flag: --prompt

steps:
  - action: harness.run
    with:
      prompt: Summarize the repository state
      provider: gemini
      model: gemini-2.5-pro
      yolo: true
`,
		},
		{
			name: "HarnessRunWithContainer",
			spec: `
steps:
  - action: harness.run
    container:
      image: localhost/reviewer-claude:latest
    with:
      prompt: Summarize the repository state
      provider: claude
`,
		},
		{
			name: "RejectContainerRuntimeKey",
			spec: `
steps:
  - action: harness.run
    container:
      image: localhost/reviewer-claude:latest
      runtime: podman
    with:
      prompt: Summarize the repository state
      provider: claude
`,
			// Runtime selection is service-level (DAGU_CONTAINER_RUNTIME), not a YAML
			// field. The container schema sets additionalProperties:false, so a stray
			// runtime: key must fail validation as an unknown property. This guards the
			// contract that the removed per-step field cannot be reintroduced silently.
			wantErr: "steps",
		},
		{
			name: "RequirePromptFlagForFlagPromptMode",
			spec: `
harnesses:
  gemini:
    binary: gemini
    prompt_mode: flag

steps:
  - action: harness.run
    with:
      prompt: Summarize the repository state
      provider: gemini
`,
			wantErr: "harnesses",
		},
		{
			name: "RejectPromptFlagOutsideFlagPromptMode",
			spec: `
harnesses:
  gemini:
    binary: gemini
    prompt_mode: stdin
    prompt_flag: --prompt

steps:
  - action: harness.run
    with:
      prompt: Summarize the repository state
      provider: gemini
`,
			wantErr: "harnesses",
		},
		{
			name: "RejectInvalidFallbackShape",
			spec: `
harness:
  provider: claude
  fallback:
    provider: codex

steps:
  - run: Write tests
`,
			wantErr: "harness",
		},
		{
			name: "RejectNestedFallbackInFallbackProvider",
			spec: `
steps:
  - action: harness.run
    with:
      prompt: Write tests
      provider: claude
      fallback:
        - provider: codex
          fallback:
            - provider: copilot
`,
			wantErr: "steps",
		},
		{
			name: "AcceptCustomAndInterpolatedProviders",
			spec: `
harnesses:
  team-agent:
    binary: team-agent

steps:
  - action: harness.run
    with:
      prompt: Write tests
      provider: ${HARNESS_PROVIDER}
      fallback:
        - provider: team-agent
`,
		},
		{
			name: "AcceptStepSkills",
			spec: `
steps:
  - action: harness.run
    with:
      prompt: Implement the plan
      provider: claude
      skills:
        - source: obra/superpowers@22f0b463e7a5e579904dd6211a520321035526f7
          name: test-driven-development
        - refund-policy
`,
		},
		{
			name: "RejectSkillNameWithUpperCase",
			spec: `
steps:
  - action: harness.run
    with:
      prompt: Draft the reply
      provider: claude
      skills: [Refund-Policy]
`,
			wantErr: "steps",
		},
		{
			name: "RejectSkillsInHarnessDefaults",
			spec: `
harness:
  provider: claude
  skills:
    - source: obra/superpowers
      name: test-driven-development

steps:
  - action: harness.run
    with:
      prompt: Implement the plan
`,
			wantErr: "harness",
		},
		{
			name: "AcceptMCPServersOnStep",
			spec: `
steps:
  - action: harness.run
    with:
      prompt: Implement the plan
      provider: claude
      mcp_servers: [github, {connection: tracker, tools: [search], unattended: [search]}]
`,
		},
		{
			name: "RejectMCPServersInStepFallback",
			spec: `
steps:
  - action: harness.run
    with:
      prompt: Implement the plan
      provider: claude
      fallback:
        - provider: codex
          mcp_servers: [github]
`,
			wantErr: "steps",
		},
		{
			name: "RejectMCPServersInTemplateFallback",
			spec: `
actions:
  review:
    input_schema: {type: object}
    template:
      action: harness.run
      with:
        provider: claude
        prompt: Review
        fallback:
          - provider: claude
            mcp_servers: [github]
steps:
  - action: review
`,
			wantErr: "actions",
		},
		{
			name: "Args",
			spec: `
harness:
  provider: claude
  args: ["--verbose"]
steps:
  - action: harness.run
    with:
      prompt: Review
      stdin: diff
      model: sonnet
      args: ["--max-turns", "5"]
      fallback:
        - provider: codex
          args: []
`,
		},
		{
			name: "ArgsBesideFlagKey",
			spec: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review
      verbose: true
      args: ["--max-turns", "5"]
`,
			wantErr: "steps",
		},
		{
			name: "ArgsBesideFlagKeyInFallback",
			spec: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review
      fallback:
        - provider: codex
          full_auto: true
          args: []
`,
			wantErr: "steps",
		},
		{
			// prompt and stdin are inputs only in the with of a harness.run
			// step; elsewhere they pass to the CLI as flags.
			name: "ArgsBesideInputInFallback",
			spec: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review
      fallback:
        - provider: codex
          stdin: diff
          args: []
`,
			wantErr: "steps",
		},
		{
			name: "ArgsBesideInputInDefaults",
			spec: `
harness:
  provider: claude
  prompt: Review
  args: []
steps:
  - action: harness.run
    with:
      prompt: Review
`,
			wantErr: "harness",
		},
		{
			name: "ArgsBesideInputOfTypeHarness",
			spec: `
steps:
  - type: harness
    command: Review
    with:
      provider: claude
      prompt: Review
      args: []
`,
			wantErr: "steps",
		},
		{
			name: "ArgsNotStrings",
			spec: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review
      args: ["--max-turns", 5]
`,
			wantErr: "steps",
		},
		{
			// Defaults reach only the harness steps that run them, which
			// dagu validate checks; mcp-servers is a raw CLI flag.
			name: "AcceptMCPServersInDefaultsAndRawFlag",
			spec: `
harness:
  provider: claude
  mcp_servers: [github]

steps:
  - run: echo hello
  - action: harness.run
    with:
      prompt: Implement the plan
      mcp-servers: [github]
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaRepoCopyMatchesEmbeddedSchema(t *testing.T) {
	t.Parallel()

	_, thisFile, _, ok := runtime.Caller(0)
	require.True(t, ok)

	repoSchemaPath := filepath.Join(filepath.Dir(thisFile), "..", "..", "..", "schemas", "dag.schema.json")
	repoSchemaJSON, err := os.ReadFile(repoSchemaPath)
	require.NoError(t, err)
	require.Equal(t, string(DAGSchemaJSON), string(repoSchemaJSON))
}

func TestDAGSchemaAcceptsFileDependencies(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	for _, spec := range []string{
		"steps:\n  - run: echo scalar\n    dependencies: scripts/run.sh\n",
		"steps:\n  - run: echo array\n    dependencies: [scripts/**, config/app.yaml]\n",
	} {
		doc := mustParseYAMLDocument(t, spec)
		require.NoError(t, resolved.Validate(doc))
	}
}

func TestDAGSchemaRequiresIDForBuildDeclarations(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	tests := []struct {
		name    string
		spec    string
		wantErr bool
	}{
		{
			name: "inputs require id",
			spec: `
steps:
  - run: echo build
    inputs:
      - name: source
        path: source.txt
`,
			wantErr: true,
		},
		{
			name: "inputs with id are valid schema",
			spec: `
steps:
  - id: build
    run: echo build
    inputs:
      - name: source
        path: source.txt
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := resolved.Validate(mustParseYAMLDocument(t, tt.spec))
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestDAGSchemaStepStdin(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	tests := []struct {
		name    string
		spec    string
		wantErr bool
	}{
		{
			name: "stdin accepts a path",
			spec: `
steps:
  - id: summarize
    stdin: ${fetch.stdout}
    run: cat
`,
		},
		{
			name: "stdin rejects a non-string",
			spec: `
steps:
  - id: summarize
    stdin:
      artifact: in.txt
    run: cat
`,
			wantErr: true,
		},
		{
			name: "stdin is not allowed on a human task",
			spec: `
steps:
  - id: approve
    action: human.task
    stdin: in.txt
    with:
      prompt: ok?
`,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := resolved.Validate(mustParseYAMLDocument(t, tt.spec))
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

// resolvedDAGSchema resolves the DAG schema once: resolving takes seconds
// under the race detector, and a resolved schema only reads its state as it
// validates, so the tests share it.
var resolvedDAGSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	var schema jsonschema.Schema
	if err := json.Unmarshal(DAGSchemaJSON, &schema); err != nil {
		return nil, err
	}
	return schema.Resolve(&jsonschema.ResolveOptions{})
})

func mustResolveDAGSchema(t *testing.T) *jsonschema.Resolved {
	t.Helper()

	resolved, err := resolvedDAGSchema()
	require.NoError(t, err)
	return resolved
}

func mustResolveDAGSchemaDefinition(t *testing.T, name string) *jsonschema.Resolved {
	t.Helper()

	var root jsonschema.Schema
	require.NoError(t, json.Unmarshal(DAGSchemaJSON, &root))

	_, ok := root.Definitions[name]
	require.True(t, ok, "schema definition %q should exist", name)

	schema := jsonschema.Schema{
		Ref:         "#/definitions/" + name,
		Definitions: root.Definitions,
	}

	resolved, err := schema.Resolve(&jsonschema.ResolveOptions{})
	require.NoError(t, err)
	return resolved
}

func mustParseYAMLDocument(t *testing.T, spec string) map[string]any {
	t.Helper()

	var doc map[string]any
	require.NoError(t, yaml.Unmarshal([]byte(spec), &doc))
	return doc
}

func firstStepConfig(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()

	steps, ok := doc["steps"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, steps)

	step, ok := steps[0].(map[string]any)
	require.True(t, ok)

	if config, ok := step["with"].(map[string]any); ok {
		return config
	}
	config, ok := step["config"].(map[string]any)
	require.True(t, ok)
	return config
}

func TestDAGSchemaHTTPRequestWithFields(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			// Regression (#2602): output, form and files are documented `with`
			// fields of http.request and supported by the executor, but the
			// schema rejected them (additionalProperties: false).
			name: "HTTPRequestOutputFormFiles",
			spec: `
steps:
  - id: fetch
    action: http.request
    with:
      method: POST
      url: https://api.example.com/uploads
      form:
        description: nightly-report
      files:
        document: ./report.pdf
      output: ./response.json
`,
		},
		{
			// The executor rejects body combined with the multipart fields;
			// the schema mirrors that (#2602 review).
			name: "RejectHTTPRequestBodyWithForm",
			spec: `
steps:
  - id: upload
    action: http.request
    with:
      method: POST
      url: https://api.example.com/uploads
      body: '{"key": "value"}'
      form:
        description: nightly-report
`,
			wantErr: "did not validate",
		},
		{
			name: "HTTPRequestBodyOnly",
			spec: `
steps:
  - id: fetch
    action: http.request
    with:
      method: POST
      url: https://api.example.com/data
      body: '{"key": "value"}'
`,
		},
		{
			name: "HTTPRequestOutputOnly",
			spec: `
steps:
  - id: fetch
    action: http.request
    with:
      method: GET
      url: https://api.example.com/data
      output: ./data.json
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, tt.spec)
			err := resolved.Validate(doc)
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestDAGSchemaLLMThinkingEffort(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	for effort, valid := range map[string]bool{
		"none":    true,
		"minimal": true,
		"xhigh":   true,
		"max":     true,
		"extreme": false,
	} {
		t.Run(effort, func(t *testing.T) {
			t.Parallel()
			doc := mustParseYAMLDocument(t, `
llm:
  provider: anthropic
  model: claude-opus-5-5
  thinking:
    enabled: true
    effort: `+effort+`
steps:
  - run: echo ok
`)
			err := resolved.Validate(doc)
			if valid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}

func TestDAGSchemaLLMProviderOrder(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	for name, tc := range map[string]struct {
		llm   string
		valid bool
	}{
		"shared list": {llm: `
  provider: openrouter
  model: openai/gpt-6.1-terra
  provider_order: [azure/eu, openai]`, valid: true},
		"shared scalar": {llm: `
  provider: openrouter
  model: openai/gpt-6.1-terra
  provider_order: azure/eu`},
		"entry list": {llm: `
  model:
    - provider: openrouter
      name: openai/gpt-6.1-terra
      provider_order: [azure/eu, openai]`, valid: true},
		"entry scalar": {llm: `
  model:
    - provider: openrouter
      name: openai/gpt-6.1-terra
      provider_order: azure/eu`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			doc := mustParseYAMLDocument(t, "llm:"+tc.llm+`
steps:
  - action: chat.completion
    with:
      prompt: Hello.
`)
			err := resolved.Validate(doc)
			if tc.valid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}

// A chat.completion step names a model connection under with, in a model
// entry, or through the DAG-level llm block, never beside provider,
// base_url, api_key_name, or a model list. Another action takes no
// connection, in its llm block or in a model entry.
func TestDAGSchemaChatConnection(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	for name, tc := range map[string]struct {
		doc   string
		valid bool
	}{
		"step": {doc: `
steps:
  - action: chat.completion
    with: {connection: anthropic-main, model: claude-sonnet-4-6, prompt: Hi.}
`, valid: true},
		"entry": {doc: `
steps:
  - action: chat.completion
    with:
      prompt: Hi.
      model:
        - {provider: openai, name: gpt-4o}
        - {connection: anthropic-main, name: claude-sonnet-4-6}
`, valid: true},
		"dag default": {doc: `
llm: {connection: anthropic-main, model: claude-sonnet-4-6}
steps:
  - action: chat.completion
    with: {prompt: Hi.}
`, valid: true},
		"step provider": {doc: `
steps:
  - action: chat.completion
    with: {connection: anthropic-main, provider: anthropic, model: m, prompt: Hi.}
`},
		"entry base url": {doc: `
steps:
  - action: chat.completion
    with:
      prompt: Hi.
      model: [{connection: anthropic-main, base_url: "https://api.example.com", name: m}]
`},
		"entry without provider": {doc: `
steps:
  - action: chat.completion
    with:
      prompt: Hi.
      model: [{name: m}]
`},
		"reference": {doc: `
steps:
  - action: chat.completion
    with: {connection: "${CONN}", model: m, prompt: Hi.}
`},
		"other action": {doc: `
steps:
  - action: browser.run
    with:
      llm: {connection: anthropic-main, model: m}
      url: https://portal.example.com
      do:
        - act: Sign in
`},
		"other action entry": {doc: `
steps:
  - action: browser.run
    with:
      llm: {model: [{connection: anthropic-main, name: m}]}
      url: https://portal.example.com
      do:
        - act: Sign in
`},
		"step model list": {doc: `
steps:
  - action: chat.completion
    with:
      connection: anthropic-main
      prompt: Hi.
      model: [{connection: openai-team, name: gpt-4o}]
`},
		"step provider list": {doc: `
steps:
  - action: chat.completion
    with: {connection: anthropic-main, model: [{provider: openai, name: m}], prompt: Hi.}
`},
		"legacy step model list": {doc: `
steps:
  - type: chat
    llm:
      connection: anthropic-main
      model: [{connection: openai-team, name: gpt-4o}]
    messages: [{role: user, content: Hi.}]
`},
		"legacy step": {doc: `
steps:
  - type: chat
    llm: {connection: anthropic-main, model: claude-sonnet-4-6}
    messages: [{role: user, content: Hi.}]
`, valid: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := resolved.Validate(mustParseYAMLDocument(t, tc.doc))
			if tc.valid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}

// A harness.run attempt takes connection, model, and effort. The schema
// rejects only a connection beside a provider that is a reference: whether
// a provider is a built-in CLI depends on the harnesses entries, which can
// replace one, so the loader makes the checks that depend on it, and the
// schema accepts each form that the loader may accept.
func TestDAGSchemaHarnessConnection(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	for name, tc := range map[string]struct {
		doc   string
		valid bool
	}{
		"step": {doc: `
steps:
  - action: harness.run
    with: {provider: codex, connection: openai-team, model: "${MODEL}", effort: high, prompt: Review.}
`, valid: true},
		"fallback": {doc: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review.
      fallback: [{provider: pi, connection: openai-team, model: gpt-5, effort: xhigh}]
`, valid: true},
		"custom harness": {doc: `
harnesses:
  my-cli: {binary: my-agent}
steps:
  - action: harness.run
    with: {provider: my-cli, connection: "${PROFILE}", prompt: Review.}
`, valid: true},
		"custom harness named like a built-in": {doc: `
harnesses:
  claude: {binary: my-agent}
  gemini: {binary: my-agent}
steps:
  - action: harness.run
    with: {provider: claude, connection: "${PROFILE}", effort: extreme, settings: ./s.json, prompt: Review.}
  - action: harness.run
    with: {provider: gemini, connection: "${PROFILE}", prompt: Review.}
`, valid: true},
		"option set to false": {doc: `
steps:
  - action: harness.run
    with: {provider: claude, connection: openai-team, model: sonnet, settings: false, prompt: Review.}
  - action: harness.run
    with: {provider: opencode, connection: openai-team, model: m, managed: false, attach: false, prompt: Review.}
`, valid: true},
		"provider reference": {doc: `
steps:
  - action: harness.run
    with: {provider: "${CLI}", connection: openai-team, model: m, prompt: Review.}
`},
		"fallback provider reference": {doc: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review.
      fallback: [{provider: "${CLI}", connection: openai-team, model: m}]
`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := resolved.Validate(mustParseYAMLDocument(t, tc.doc))
			if tc.valid {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
		})
	}
}

func TestDAGSchemaLocalRegistry(t *testing.T) {
	resolved := mustResolveDAGSchema(t)
	for _, tc := range []struct {
		name     string
		registry map[string]any
		valid    bool
	}{
		{"POSIX", map[string]any{"type": "local", "path": "/etc/registry.yaml"}, true},
		{"Windows", map[string]any{"type": "local", "path": `C:\dagu\registry.yaml`}, true},
		{"UNC", map[string]any{"type": "local", "path": `\\server\share\registry.yaml`}, true},
		{"Missing", map[string]any{"type": "local"}, false},
		{"Empty", map[string]any{"type": "local", "path": ""}, false},
		{"Relative", map[string]any{"type": "local", "path": "registry.yaml"}, false},
		{"DriveRelative", map[string]any{"type": "local", "path": `C:registry.yaml`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := resolved.Validate(map[string]any{"tools": map[string]any{"registry": tc.registry, "packages": []any{"example/tool@v1.0.0"}}, "steps": []any{map[string]any{"run": "tool"}}})
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

// The schema must accept every field the DAG parser accepts and reject fields
// the parser rejects, so editors and MCP previews agree with `dagu validate`.
// Each sample runs through both the schema and the parser.
func TestDAGSchemaAgreesWithParser(t *testing.T) {
	t.Parallel()

	const digest = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	resolved := mustResolveDAGSchema(t)
	tests := []struct {
		name   string
		source string
		valid  bool
	}{
		{"wait mail", `
mail_on: {wait: true}
wait_mail: {from: dagu@example.com, to: ops@example.com}
steps: [{run: "true"}]
`, true},
		{"SMTP OAuth", `
smtp:
  username: alerts@example.com
  oauth: {provider: microsoft, tenant_id: t, client_id: c, client_secret: s}
steps: [{run: "true"}]
`, true},
		{"tool digest", `
tools:
  packages:
    - {package: jqlang/jq, version: jq-1.7.1, digest: ` + digest + `}
steps: [{run: "true"}]
`, true},
		{"tool shorthand digest", `
tools: [jqlang/jq@jq-1.7.1#` + digest + `]
steps: [{run: "true"}]
`, true},
		{"DAG LLM tools", `
llm: {provider: openai, model: gpt-4o, tools: [calculator], max_tool_iterations: 5}
steps: [{run: "true"}]
`, true},
		{"DAG LLM dags", `
llm: {provider: openai, model: gpt-4o, dags: [{name: calculator}]}
steps: [{run: "true"}]
`, true},
		{"DAG LLM dags with params", `
llm: {provider: openai, model: gpt-4o, dags: [{name: calculator, params: {a: 1, b: {from_ai: true}}}]}
steps: [{run: "true"}]
`, true},
		{"DAG LLM dags with a bad from_ai", `
llm: {provider: openai, model: gpt-4o, dags: [{name: calculator, params: {a: {from_ai: false}}}]}
steps: [{run: "true"}]
`, false},
		{"DAG LLM dags and the list form", `
llm: {provider: openai, model: gpt-4o, dags: [{name: calculator}], tools: [other]}
steps: [{run: "true"}]
`, false},
		{"DAG LLM tool map", `
llm: {provider: openai, model: gpt-4o, tools: {dags: [{name: calculator}]}}
steps: [{run: "true"}]
`, false},
		{"DAG LLM blank tool name", `
llm: {provider: openai, model: gpt-4o, dags: [{name: " "}]}
steps: [{run: "true"}]
`, false},
		// The loader trims a name before it applies the limit of 64
		// characters, in both forms.
		{"DAG LLM padded name of 64 characters", `
llm: {provider: openai, model: gpt-4o, dags: [{name: " ` + strings.Repeat("a", 64) + ` "}]}
steps: [{run: "true"}]
`, true},
		{"DAG LLM name above 64 characters", `
llm: {provider: openai, model: gpt-4o, dags: [{name: ` + strings.Repeat("a", 65) + `}]}
steps: [{run: "true"}]
`, false},
		{"DAG LLM padded list item of 64 characters", `
llm: {provider: openai, model: gpt-4o, tools: [" ` + strings.Repeat("a", 64) + ` "]}
steps: [{run: "true"}]
`, true},
		{"DAG LLM list item above 64 characters", `
llm: {provider: openai, model: gpt-4o, tools: [` + strings.Repeat("a", 65) + `]}
steps: [{run: "true"}]
`, false},
		{"DAG-level Redis TLS", `
redis: {host: localhost, tls: true}
steps: [{action: redis.ping}]
`, true},
		{"DAG-level Redis TLS file", `
redis: {host: localhost, tls: true, tls_ca: /etc/ssl/ca.pem}
steps: [{action: redis.ping}]
`, false},
		{"step worker_selector labels", `
steps:
  - action: dag.run
    with: {dag: child}
    worker_selector: {gpu: "true"}
`, true},
		{"step worker_selector local", `
steps:
  - action: dag.run
    with: {dag: child}
    worker_selector: local
`, false},
		{"SMTP OAuth blank extra credential", `
smtp:
  username: alerts@example.com
  oauth: {provider: microsoft, tenant_id: t, client_id: c, client_secret: s, refresh_token: ""}
steps: [{run: "true"}]
`, true},
		{"SMTP OAuth Google service account", `
smtp:
  username: alerts@example.com
  oauth: {provider: google_service_account, service_account_json: "{}"}
steps: [{run: "true"}]
`, true},
		{"SMTP OAuth Google service account with client ID", `
smtp:
  username: alerts@example.com
  oauth: {provider: google_service_account, service_account_json: "{}", client_id: c}
steps: [{run: "true"}]
`, false},
		{"SMTP OAuth Google refresh token", `
smtp:
  username: alerts@example.com
  oauth: {provider: google_refresh, client_id: c, client_secret: s, refresh_token: r}
steps: [{run: "true"}]
`, true},
		{"SMTP OAuth Google refresh without token", `
smtp:
  username: alerts@example.com
  oauth: {provider: google_refresh, client_id: c, client_secret: s}
steps: [{run: "true"}]
`, false},
		{"one tool round", `
llm: {provider: openai, model: gpt-4o, max_tool_iterations: 1}
steps: [{run: "true"}]
`, true},
		{"no tool rounds", `
llm: {provider: openai, model: gpt-4o, max_tool_iterations: 0}
steps: [{run: "true"}]
`, false},
		{"openai-codex provider", `
llm: {provider: openai-codex, model: gpt-5}
steps: [{run: "true"}]
`, false},
		{"chat provider", `
steps:
  - action: chat.completion
    with: {provider: openai, model: gpt-5, prompt: hi}
`, true},
		{"chat max_file_chars", `
steps:
  - action: chat.completion
    with: {provider: openai, model: gpt-5, prompt: hi, files: logs/*.log, max_file_chars: 400000}
`, true},
		{"chat max_file_chars zero", `
steps:
  - action: chat.completion
    with: {provider: openai, model: gpt-5, prompt: hi, files: logs/*.log, max_file_chars: 0}
`, false},
		{"chat mcp_servers", `
steps:
  - action: chat.completion
    with:
      provider: openai
      model: gpt-5
      prompt: hi
      mcp_servers: [docs, {connection: tracker, tools: [search], unattended: [search]}]
`, true},
		{"chat mcp_servers name not a connection name", `
steps:
  - action: chat.completion
    with: {provider: openai, model: gpt-5, prompt: hi, mcp_servers: [Docs]}
`, false},
		{"chat mcp_servers blank tool", `
steps:
  - action: chat.completion
    with: {provider: openai, model: gpt-5, prompt: hi, mcp_servers: [{connection: docs, tools: [" "]}]}
`, false},
		{"chat mcp_servers inline entry", `
steps:
  - action: chat.completion
    with:
      provider: openai
      model: gpt-5
      prompt: hi
      mcp_servers: [{name: docs, url: "https://docs.example.com/mcp", headers: {x-api-key: "${DOCS_KEY}"}, unattended: [search]}]
`, true},
		{"chat mcp_servers inline entry named dagu", `
steps:
  - action: chat.completion
    with: {provider: openai, model: gpt-5, prompt: hi, mcp_servers: [{name: dagu, url: "https://docs.example.com/mcp"}]}
`, false},
		{"chat mcp_servers entry without connection", `
steps:
  - action: chat.completion
    with: {provider: openai, model: gpt-5, prompt: hi, mcp_servers: [{tools: [search]}]}
`, false},
		{"chat unknown provider", `
steps:
  - action: chat.completion
    with: {provider: bogus, model: gpt-5, prompt: hi}
`, false},
		{"chat unknown fallback provider", `
steps:
  - action: chat.completion
    with:
      prompt: hi
      model: [{provider: bogus, name: m}]
`, false},
		{"chat unbraced provider reference", `
steps:
  - id: fetch
    run: echo openai
  - action: chat.completion
    with: {provider: $fetch.stdout, model: gpt-5, prompt: hi}
`, true},
		{"chat unbraced fallback provider reference", `
steps:
  - id: fetch
    run: echo openai
  - action: chat.completion
    with:
      prompt: hi
      model: [{provider: $fetch.stdout, name: m}]
`, true},
		// A plain $NAME is not a value reference, so it names an unknown
		// provider in both the schema and the parser.
		{"chat plain unbraced provider", `
steps:
  - action: chat.completion
    with: {provider: $PROVIDER, model: gpt-5, prompt: hi}
`, false},
		{"SMTP OAuth missing tenant", `
smtp:
  username: alerts@example.com
  oauth: {provider: microsoft, client_id: c, client_secret: s}
steps: [{run: "true"}]
`, false},
		{"SMTP OAuth blank secret", `
smtp:
  username: alerts@example.com
  oauth: {provider: microsoft, tenant_id: t, client_id: c, client_secret: "  "}
steps: [{run: "true"}]
`, false},
		{"SMTP OAuth without username", `
smtp:
  oauth: {provider: microsoft, tenant_id: t, client_id: c, client_secret: s}
steps: [{run: "true"}]
`, false},
		{"SMTP OAuth with password", `
smtp:
  username: alerts@example.com
  password: p
  oauth: {provider: microsoft, tenant_id: t, client_id: c, client_secret: s}
steps: [{run: "true"}]
`, false},
		{"malformed tool digest", `
tools:
  packages:
    - {package: jqlang/jq, version: jq-1.7.1, digest: md5:abc}
steps: [{run: "true"}]
`, false},
		{"malformed shorthand digest", `
tools: [jqlang/jq@jq-1.7.1#md5:abc]
steps: [{run: "true"}]
`, false},
		{"latest shorthand with digest", `
tools: [jqlang/jq@latest#` + digest + `]
steps: [{run: "true"}]
`, false},
		{"zero step policy values", `
defaults: {repeat_policy: {repeat: while, exit_code: [1], interval_sec: 0, max_interval_sec: 0}}
steps:
  - {run: "true", retry_policy: {limit: 0, interval_sec: 0}}
  - {run: "true", repeat_policy: {repeat: while, exit_code: [1], interval_sec: 0, max_interval_sec: 0}}
`, true},
		{"negative step policy values", `
defaults: {repeat_policy: {repeat: while, exit_code: [1], interval_sec: -1, max_interval_sec: -1}}
steps:
  - {run: "true", retry_policy: {limit: -1, interval_sec: -1}}
  - {run: "true", repeat_policy: {repeat: while, exit_code: [1], interval_sec: -1, max_interval_sec: -1}}
`, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			schemaErr := resolved.Validate(mustParseYAMLDocument(t, tt.source))
			_, parserErr := spec.LoadYAML(context.Background(), []byte(tt.source))
			if tt.valid {
				require.NoError(t, schemaErr, "schema")
				require.NoError(t, parserErr, "parser")
				return
			}
			require.Error(t, schemaErr, "schema")
			require.Error(t, parserErr, "parser")
		})
	}
}

func TestDAGSchemaCredentials(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr bool
	}{
		{
			name: "DAGLevelSecretsAndBastion",
			spec: `
ssh:
  user: deploy
  host: app.example.com
  timeout: 30s
  key: {secret: ssh/deploy-key}
  passphrase: {secret: ssh/deploy-passphrase}
  bastion:
    host: jump.example.com
    user: ops
    key: {file: /keys/jump}
    password: {secret: ssh/jump-password}
steps:
  - run: hostname
`,
		},
		{
			name: "RegistryAuths",
			spec: `
registry_auths:
  ghcr.io: {username: puller, password: {secret: ci/ghcr}}
  quay.io: {username: puller, password: "${env.QUAY_TOKEN}"}
  registry.example.com: {auth: {secret: ci/example}}
steps:
  - run: hostname
`,
		},
		{
			name: "RegistryAuthsRejectFile",
			spec: `
registry_auths:
  ghcr.io: {username: puller, password: {file: /token}}
steps:
  - run: hostname
`,
			wantErr: true,
		},
		{
			name: "SSHRunCredentials",
			spec: `
steps:
  - action: ssh.run
    with:
      command: hostname
      host: app.example.com
      key: ~/.ssh/id_ed25519
      passphrase: literal
      bastion: {host: jump.example.com, password: {secret: ssh/jump}}
`,
		},
		{
			name: "SFTPCredentials",
			spec: `
steps:
  - action: sftp.download
    with:
      host: app.example.com
      source: /srv/a
      destination: ./a
      password: {secret: ssh/password}
      bastion: {host: jump.example.com, passphrase: {secret: ssh/jump-passphrase}}
`,
		},
		{
			name: "RejectBadRef",
			spec: `
steps:
  - action: ssh.run
    with: {command: hostname, host: app, key: {secret: Bad_Ref}}
`,
			wantErr: true,
		},
		{
			name: "RejectUnknownField",
			spec: `
ssh:
  user: deploy
  host: app
  password: {secrte: ssh/password}
steps:
  - run: hostname
`,
			wantErr: true,
		},
		{
			name: "RejectSecretAndFile",
			spec: `
steps:
  - action: sftp.upload
    with: {host: app, source: a, destination: b, key: {secret: ssh/key, file: /k}}
`,
			wantErr: true,
		},
		{
			name: "RejectFileForPassword",
			spec: `
steps:
  - action: ssh.run
    with: {command: hostname, host: app, password: {file: /pw}}
`,
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := resolved.Validate(mustParseYAMLDocument(t, tt.spec))
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}

func TestDAGSchemaNodeTargeting(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr bool
	}{
		{name: "SelectorString", spec: "steps:\n  - run: \"true\"\n    nodes: web,env=prod\n"},
		{name: "SelectorList", spec: "steps:\n  - run: \"true\"\n    nodes: [web, \"!canary\"]\n"},
		{name: "Object", spec: "steps:\n  - action: dag.run\n    with: {dag: deploy-one}\n    nodes: {labels: web, max_concurrent: 2, keep_going: true}\n"},
		{name: "Names", spec: "steps:\n  - run: \"true\"\n    nodes: {names: [web01, web03], max_concurrent: 2}\n"},
		{name: "NodeRequired", spec: "node: required\nsteps:\n  - run: \"true\"\n"},
		{name: "RejectUnknownObjectField", spec: "steps:\n  - run: \"true\"\n    nodes: {labels: web, rank_by: name}\n", wantErr: true},
		{name: "RejectMissingLabels", spec: "steps:\n  - run: \"true\"\n    nodes: {max_concurrent: 2}\n", wantErr: true},
		{name: "RejectNamesWithLabels", spec: "steps:\n  - run: \"true\"\n    nodes: {names: [web01], labels: web}\n", wantErr: true},
		{name: "RejectEmptyNames", spec: "steps:\n  - run: \"true\"\n    nodes: {names: []}\n", wantErr: true},
		{name: "RejectNameReference", spec: "steps:\n  - run: \"true\"\n    nodes: {names: [\"${params.host}\"]}\n", wantErr: true},
		{name: "RejectMaxConcurrentZero", spec: "steps:\n  - run: \"true\"\n    nodes: {labels: web, max_concurrent: 0}\n", wantErr: true},
		{name: "RejectNodeValue", spec: "node: optional\nsteps:\n  - run: \"true\"\n", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := resolved.Validate(mustParseYAMLDocument(t, tt.spec))
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
		})
	}
}
