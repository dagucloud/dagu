// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"testing"

	cmnvalue "github.com/dagucloud/dagu/v3/internal/cmn/value"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadYAMLWithResultReturnsValueReferenceNotices(t *testing.T) {
	t.Parallel()

	result, err := spec.LoadYAMLWithResult(context.Background(), []byte(`
name: notices
consts:
  - image: ${consts.missing}
steps:
  - run: echo ok
`))

	require.NoError(t, err)
	require.NotNil(t, result.DAG)
	require.Len(t, result.ValueReferenceNotices, 1)

	got := result.ValueReferenceNotices[0]
	assert.Equal(t, "consts.image", got.FieldPath)
	assert.Equal(t, "${consts.missing}", got.Token)
	assert.Contains(t, got.Message, "was left unchanged")
}

func TestLoadYAMLWithResultInspectsWorkflowFieldsForValueReferenceNotices(t *testing.T) {
	t.Parallel()

	result, err := spec.LoadYAMLWithResult(context.Background(), []byte(`
name: notices
params:
  - name: environment
    required: true
steps:
  - run: echo ${params.environment}
`))

	require.NoError(t, err)
	require.NotNil(t, result.DAG)
	require.Len(t, result.ValueReferenceNotices, 1)

	got := result.ValueReferenceNotices[0]
	assert.Equal(t, "steps[0].run", got.FieldPath)
	assert.Equal(t, "${params.environment}", got.Token)
	assert.Contains(t, got.Message, "was left unchanged")
}

func TestLoadYAMLWithResultPreservesMapEnvOrder(t *testing.T) {
	t.Parallel()

	result, err := spec.LoadYAMLWithResult(context.Background(), []byte(`
working_dir: .
env:
  SERVICE: api
  HOST: ${env.SERVICE}.internal
steps:
  - run: echo ok
`))

	require.NoError(t, err)
	require.NotNil(t, result.DAG)
	assert.Equal(t, []string{"SERVICE=api", "HOST=api.internal"}, result.DAG.Env)
	assert.Empty(t, result.ValueReferenceNotices)
}

// An alias in a map env resolves like any other alias, and keeps its place.
func TestLoadYAMLWithResultResolvesMapEnvAliases(t *testing.T) {
	t.Parallel()

	result, err := spec.LoadYAMLWithResult(context.Background(), []byte(`
working_dir: .
env:
  REGION: &region ap-northeast-1
  BUCKET_REGION: *region
  SERVICE: api
steps:
  - run: echo ok
`))

	require.NoError(t, err)
	require.NotNil(t, result.DAG)
	assert.Equal(t, []string{"REGION=ap-northeast-1", "BUCKET_REGION=ap-northeast-1", "SERVICE=api"}, result.DAG.Env)
}

func TestLoadYAMLWithResultReportsEnvNoticesWithEarlierEnvScope(t *testing.T) {
	t.Parallel()

	result, err := spec.LoadYAMLWithResult(context.Background(), []byte(`
working_dir: .
env:
  - SERVICE=api
  - HOST=${env.SERVICE}.internal
  - SELF=${env.SELF}
  - LATER=$AFTER
  - AFTER=done
steps:
  - run: echo ok
`), spec.WithoutEval())

	require.NoError(t, err)
	require.NotNil(t, result.DAG)

	tokens := make([]string, 0, len(result.ValueReferenceNotices))
	for _, notice := range result.ValueReferenceNotices {
		tokens = append(tokens, notice.Token)
	}
	assert.NotContains(t, tokens, "${env.SERVICE}")
	assert.Contains(t, tokens, "${env.SELF}")
	assert.Contains(t, tokens, "$AFTER")
}

func TestLoadYAMLWithResultUsesDAGEnvScopeForWorkflowNoticePass(t *testing.T) {
	t.Parallel()

	result, err := spec.LoadYAMLWithResult(context.Background(), []byte(`
working_dir: .
env:
  - SERVICE=api
steps:
  - run: |
      printf '%s %s\n' "$SERVICE" "${env.SERVICE}"
`), spec.WithoutEval())

	require.NoError(t, err)
	require.NotNil(t, result.DAG)
	assert.Empty(t, result.ValueReferenceNotices)
}

func TestLoadYAMLWithResultUsesRootEnvScopeForStepWorkingDir(t *testing.T) {
	t.Parallel()

	result, err := spec.LoadYAMLWithResult(context.Background(), []byte(`
steps:
  - env:
      - STEP_DIR=work
    working_dir: ${env.STEP_DIR}
    run: echo ${env.STEP_DIR}
`), spec.WithoutEval())

	require.NoError(t, err)
	require.NotNil(t, result.DAG)
	require.Len(t, result.ValueReferenceNotices, 1)

	got := result.ValueReferenceNotices[0]
	assert.Equal(t, "steps[0].working_dir", got.FieldPath)
	assert.Equal(t, "${env.STEP_DIR}", got.Token)
	assert.Equal(t, cmnvalue.ValueReferenceReasonUnknownEnvBinding, got.Reason)
	assert.Equal(t, cmnvalue.NoticeClassRuntimeOnly, got.Class)
}

func TestLoadYAMLWithResultReportsStepOutputReferenceReasons(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		yaml       string
		wantField  string
		wantToken  string
		wantReason cmnvalue.ValueReferenceNoticeReason
	}{
		{
			name: "UnknownStepID",
			yaml: `
steps:
  - id: deploy
    run: echo ${steps.build.outputs.image}
`,
			wantField:  "steps[0].run",
			wantToken:  "${steps.build.outputs.image}",
			wantReason: cmnvalue.ValueReferenceReasonUnknownStepID,
		},
		{
			name: "SelfReference",
			yaml: `
steps:
  - id: build
    run: echo ${steps.build.outputs.image}
    outputs:
      - name: image
`,
			wantField:  "steps[0].run",
			wantToken:  "${steps.build.outputs.image}",
			wantReason: cmnvalue.ValueReferenceReasonSelfReference,
		},
		{
			name: "UnknownOutputName",
			yaml: `
steps:
  - id: build
    run: printf 'image=v1\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image
  - id: deploy
    depends: build
    run: echo ${steps.build.outputs.tag}
`,
			wantField:  "steps[1].run",
			wantToken:  "${steps.build.outputs.tag}",
			wantReason: cmnvalue.ValueReferenceReasonUnknownOutputName,
		},
		{
			name: "NamespaceUnavailableRootEnv",
			yaml: `
env:
  IMAGE: ${steps.build.outputs.image}
steps:
  - id: build
    run: printf 'image=v1\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image
`,
			wantField:  "env[0]",
			wantToken:  "${steps.build.outputs.image}",
			wantReason: cmnvalue.ValueReferenceReasonNamespaceUnavailable,
		},
		{
			name: "NamespaceUnavailableHandler",
			yaml: `
steps:
  - id: build
    run: printf 'image=v1\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image
handler_on:
  success:
    run: echo ${steps.build.outputs.image}
`,
			wantField:  "handler_on.success.run",
			wantToken:  "${steps.build.outputs.image}",
			wantReason: cmnvalue.ValueReferenceReasonNamespaceUnavailable,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result, err := spec.LoadYAMLWithResult(context.Background(), []byte(tt.yaml), spec.WithoutEval())
			require.NoError(t, err)
			require.NotNil(t, result.DAG)
			require.Len(t, result.ValueReferenceNotices, 1)

			got := result.ValueReferenceNotices[0]
			assert.Equal(t, tt.wantField, got.FieldPath)
			assert.Equal(t, tt.wantToken, got.Token)
			assert.Equal(t, tt.wantReason, got.Reason)
		})
	}
}

func TestLoadYAMLWithResultLeavesValidEscapedAndUnsupportedStepOutputTextQuiet(t *testing.T) {
	t.Parallel()

	result, err := spec.LoadYAMLWithResult(context.Background(), []byte(`
steps:
  - id: build
    run: printf 'image=v1\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image
  - id: deploy
    depends: build
    run: |
      echo ${steps.build.outputs.image}
      echo \${steps.build.outputs.image}
      echo ${steps.build.outputs.image.tag}
      echo ${steps.build-step.outputs.image}
      echo ${build.output.image}
      echo ${step.xxx.foo}
`), spec.WithoutEval())

	require.NoError(t, err)
	require.NotNil(t, result.DAG)
	assert.Empty(t, result.ValueReferenceNotices)
}

// A ${id.field} whose field is not a step property reaches the shell as
// written. The notice names ${id.output.field} only when that reference can
// read a captured output.
func TestUnknownStepPropertyNotice(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		yaml        string
		wantField   string
		wantToken   string
		wantMessage string
	}{
		{
			name: "CapturedOutput",
			yaml: `
steps:
  - id: get_pvc
    run: echo '{"summary":{"succeeded":2}}'
    output: PVC
  - id: read
    depends: get_pvc
    run: echo "${get_pvc.summary.succeeded}"
`,
			wantField:   "steps[1].run",
			wantToken:   "${get_pvc.summary.succeeded}",
			wantMessage: "${get_pvc.summary.succeeded} in steps[1].run was left unchanged because step get_pvc has no property summary. Use ${get_pvc.output.summary.succeeded} to read its captured output.",
		},
		{
			name: "ArrayRunEntry",
			yaml: `
steps:
  - id: build
    run: echo build
  - id: deploy
    depends: build
    run:
      - echo ${build.version}
      - echo done
`,
			wantField:   "steps[1].run[0]",
			wantToken:   "${build.version}",
			wantMessage: "${build.version} in steps[1].run[0] was left unchanged because step build has no property version.",
		},
		{
			name: "OwnOutput",
			yaml: `
steps:
  - id: build
    run: echo ${build.version}
    output: BUILD
`,
			wantField:   "steps[0].run",
			wantToken:   "${build.version}",
			wantMessage: "${build.version} in steps[0].run was left unchanged because step build has no property version.",
		},
		{
			name: "Slice",
			yaml: `
steps:
  - id: build
    run: echo '{"version":"1.2"}'
    output: BUILD
  - id: deploy
    depends: build
    run: echo "${build.version:0:3}"
`,
			wantField:   "steps[1].run",
			wantToken:   "${build.version:0:3}",
			wantMessage: "${build.version:0:3} in steps[1].run was left unchanged because step build has no property version.",
		},
		{
			name: "DefaultWord",
			yaml: `
steps:
  - id: build
    run: echo '{"version":"1.2"}'
    output: BUILD
  - id: deploy
    depends: build
    run: echo "${build.version:-none}"
`,
			wantField:   "steps[1].run",
			wantToken:   "${build.version:-none}",
			wantMessage: "${build.version:-none} in steps[1].run was left unchanged because step build has no property version.",
		},
		{
			name: "CommandPrecondition",
			yaml: `
steps:
  - id: build
    run: echo '{"version":"1.2"}'
    output: BUILD
  - id: deploy
    depends: build
    preconditions:
      - condition: test "${build.version}" = 1.2
    run: echo done
`,
			wantField:   "steps[1].preconditions[0].condition",
			wantToken:   "${build.version}",
			wantMessage: "${build.version} in steps[1].preconditions[0].condition was left unchanged because step build has no property version. Use ${build.output.version} to read its captured output.",
		},
		{
			name: "DAGPrecondition",
			yaml: `
preconditions:
  - condition: test "${build.version}" = 1.2
steps:
  - id: build
    run: echo '{"version":"1.2"}'
    output: BUILD
`,
			wantField:   "preconditions[0].condition",
			wantToken:   "${build.version}",
			wantMessage: "${build.version} in preconditions[0].condition was left unchanged because step build has no property version.",
		},
		{
			name: "InitHandler",
			yaml: `
handler_on:
  init:
    run: echo ${build.version}
steps:
  - id: build
    run: echo '{"version":"1.2"}'
    output: BUILD
`,
			wantField:   "handler_on.init.run",
			wantToken:   "${build.version}",
			wantMessage: "${build.version} in handler_on.init.run was left unchanged because step build has no property version.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result, err := spec.LoadYAMLWithResult(context.Background(), []byte(tt.yaml), spec.WithoutEval())
			require.NoError(t, err)
			require.Len(t, result.ValueReferenceNotices, 1)

			got := result.ValueReferenceNotices[0]
			assert.Equal(t, tt.wantField, got.FieldPath)
			assert.Equal(t, tt.wantToken, got.Token)
			assert.Equal(t, cmnvalue.ValueReferenceReasonUnknownStepProperty, got.Reason)
			assert.Equal(t, cmnvalue.NoticeClassRuntimeOnly, got.Class)
			assert.Equal(t, tt.wantMessage, got.Message)
		})
	}
}

// Text that reads a step property, that Dagu passes on as written, or whose
// name a declared binding may hold must not be reported as an unknown step
// property.
func TestNoUnknownStepPropertyNotice(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		yaml string
	}{
		{
			name: "StepPropertiesAndOtherNames",
			yaml: `
steps:
  - id: build
    run: echo '{"version":1}'
    output: BUILD
  - id: deploy
    depends: build
    run: echo ${build.output.version} ${build.stdout} ${build.exit_code} ${BUILD.version} \${build.version} ${other.version}
`,
		},
		{
			name: "VerbatimScript",
			yaml: "steps:\n" +
				"  - id: build\n" +
				"    run: echo build\n" +
				"  - id: render\n" +
				"    depends: build\n" +
				"    action: js.run\n" +
				"    with:\n" +
				"      script: |\n" +
				"        const build = { version: 1 };\n" +
				"        return `${build.version}`;\n",
		},
		{
			name: "Param",
			yaml: `
params:
  - build: '{"version":1}'
steps:
  - id: build
    run: echo build
  - id: deploy
    depends: build
    run: echo ${build.version}
`,
		},
		{
			name: "StepEnv",
			yaml: `
steps:
  - id: build
    run: echo build
  - id: deploy
    depends: build
    env:
      - build: '{"version":1}'
    run: echo ${build.version}
`,
		},
		{
			name: "OutputVariable",
			yaml: `
steps:
  - id: build
    run: echo build
  - id: version
    run: echo '{"version":1}'
    output: build
  - id: deploy
    depends: [build, version]
    run: echo ${build.version}
`,
		},
		{
			name: "Secret",
			yaml: `
secrets:
  - name: build
    provider: env
    key: BUILD_JSON
steps:
  - id: build
    run: echo build
  - id: deploy
    depends: build
    run: echo ${build.version}
`,
		},
		{
			name: "DAGContainerEnv",
			yaml: `
container:
  image: alpine
  env:
    - build: '{"version":1}'
steps:
  - id: build
    run: echo build
  - id: deploy
    depends: build
    run: echo ${build.version}
`,
		},
		{
			name: "StepContainerEnv",
			yaml: `
steps:
  - id: build
    run: echo build
  - id: deploy
    depends: build
    container:
      image: alpine
      env:
        - build: '{"version":1}'
    run: echo ${build.version}
`,
		},
		{
			name: "ValueMatchPrecondition",
			yaml: `
steps:
  - id: build
    run: echo build
  - id: deploy
    depends: build
    preconditions:
      - condition: "${build.version}"
        expected: "1"
    run: echo done
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result, err := spec.LoadYAMLWithResult(context.Background(), []byte(tt.yaml), spec.WithoutEval())
			require.NoError(t, err)
			assert.Empty(t, result.ValueReferenceNotices)
		})
	}
}

// A producer whose published names only a run reveals cannot be checked before
// the run, so a reference to one must not be reported as an unknown name. The
// commands that capture their outputs also declare one, so that only the
// capture leaves their names open.
func TestNoUnknownOutputNoticeForRuntimeOnlyProducers(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "command without outputs",
			yaml: `
steps:
  - id: build
    run: echo ok
  - id: deploy
    depends: build
    run: echo ${steps.build.outputs.image}
`,
		},
		{
			name: "stdout outputs decode whole object",
			yaml: `
steps:
  - id: build
    run: echo ok
    outputs:
      - name: digest
    stdout:
      outputs:
        decode: json
  - id: deploy
    depends: build
    run: echo ${steps.build.outputs.image}
`,
		},
		{
			name: "output schema without inline properties",
			yaml: `
steps:
  - id: build
    run: echo ok
    outputs:
      - name: digest
    output_schema:
      $ref: '#/$defs/result'
      $defs:
        result:
          type: object
          properties:
            image: {type: string}
  - id: deploy
    depends: build
    run: echo ${steps.build.outputs.image}
`,
		},
		{
			name: "output schema accepting extra properties",
			yaml: `
steps:
  - id: build
    run: echo ok
    outputs:
      - name: digest
    output_schema:
      type: object
      properties:
        image: {type: string}
  - id: deploy
    depends: build
    run: echo ${steps.build.outputs.tag}
`,
		},
		{
			name: "sub DAG child names",
			yaml: `
steps:
  - id: build
    action: dag.run
    with: {dag: child}
  - id: deploy
    depends: build
    run: echo ${steps.build.outputs.image}
---
name: child
steps:
  - id: emit
    run: echo ok
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			result, err := spec.LoadYAMLWithResult(context.Background(), []byte("name: notices\n"+tc.yaml))
			require.NoError(t, err)
			for _, notice := range result.ValueReferenceNotices {
				assert.NotEqual(t, cmnvalue.ValueReferenceReasonUnknownOutputName, notice.Reason,
					"unexpected unknown output notice: %s", notice.Message)
			}
		})
	}
}

// A schema that accepts only the names it lists is a complete contract, so a
// misspelled name is still reported.
// A chat step publishes only the properties its output_schema lists, so an
// open schema still makes other names unknown.
func TestUnknownOutputNoticeForChatOutputSchema(t *testing.T) {
	t.Parallel()

	result, err := spec.LoadYAMLWithResult(context.Background(), []byte(`
name: notices
steps:
  - id: classify
    action: chat.completion
    with:
      provider: openai
      model: gpt-4o
      prompt: classify
    output_schema:
      type: object
      properties:
        category: {type: string}
  - id: record
    depends: classify
    run: echo ${steps.classify.outputs.category} ${steps.classify.outputs.amount}
`))
	require.NoError(t, err)

	var unknown []string
	for _, notice := range result.ValueReferenceNotices {
		if notice.Reason == cmnvalue.ValueReferenceReasonUnknownOutputName {
			unknown = append(unknown, notice.Token)
		}
	}
	assert.Equal(t, []string{"${steps.classify.outputs.amount}"}, unknown)
}

// The step also declares an output, so its output file adds no other name.
func TestUnknownOutputNoticeForClosedOutputSchema(t *testing.T) {
	t.Parallel()

	result, err := spec.LoadYAMLWithResult(context.Background(), []byte(`
name: notices
steps:
  - id: build
    run: echo ok
    outputs:
      - name: digest
    output_schema:
      type: object
      additionalProperties: false
      properties:
        image: {type: string}
  - id: deploy
    depends: build
    run: echo ${steps.build.outputs.tag}
`))
	require.NoError(t, err)

	var reasons []cmnvalue.ValueReferenceNoticeReason
	for _, notice := range result.ValueReferenceNotices {
		reasons = append(reasons, notice.Reason)
	}
	assert.Contains(t, reasons, cmnvalue.ValueReferenceReasonUnknownOutputName)
}
