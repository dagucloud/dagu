// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"testing"

	cmnvalue "github.com/dagucloud/dagu/v2/internal/cmn/value"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A reference that no run can resolve is a defect, which validation reports by
// default, and the notice names what the reference may mean.
func TestMistypedReferenceNotice(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		yaml        string
		wantField   string
		wantToken   string
		wantReason  cmnvalue.ValueReferenceNoticeReason
		wantMessage string
	}{
		{
			name: "StepID",
			yaml: `
steps:
  - id: build
    run: echo hi
    output: X
  - id: deploy
    depends: build
    run: echo "${biuld.output}"
`,
			wantField:   "steps[1].run",
			wantToken:   "${biuld.output}",
			wantReason:  cmnvalue.ValueReferenceReasonUnknownStepID,
			wantMessage: "${biuld.output} in steps[1].run was left unchanged because no step has the id biuld. Did you mean ${build.output}?",
		},
		{
			name: "StepIDInEnv",
			yaml: `
steps:
  - id: build
    run: echo hi
    outputs:
      - name: image
  - id: deploy
    depends: build
    env:
      IMAGE: ${biuld.outputs.image}
    run: echo "$IMAGE"
`,
			wantField:   "steps[1].env[0]",
			wantToken:   "${biuld.outputs.image}",
			wantReason:  cmnvalue.ValueReferenceReasonUnknownStepID,
			wantMessage: "${biuld.outputs.image} in steps[1].env[0] was left unchanged because no step has the id biuld. Did you mean ${build.outputs.image}?",
		},
		{
			name: "StepIDInHandler",
			yaml: `
steps:
  - id: build
    run: echo hi
handler_on:
  failure:
    run: echo "${biuld.exit_code}"
`,
			wantField:   "handler_on.failure.run",
			wantToken:   "${biuld.exit_code}",
			wantReason:  cmnvalue.ValueReferenceReasonUnknownStepID,
			wantMessage: "${biuld.exit_code} in handler_on.failure.run was left unchanged because no step has the id biuld. Did you mean ${build.exit_code}?",
		},
		{
			name: "ObjectOutputField",
			yaml: `
steps:
  - id: build
    output:
      image: v1
  - id: deploy
    depends: build
    run: echo "${build.output.iamge.tag}"
`,
			wantField:   "steps[1].run",
			wantToken:   "${build.output.iamge.tag}",
			wantReason:  cmnvalue.ValueReferenceReasonUnknownOutputName,
			wantMessage: "${build.output.iamge.tag} in steps[1].run was left unchanged because step build publishes no output.iamge. Did you mean ${build.output.image.tag}?",
		},
		{
			name: "ClosedSchemaField",
			yaml: `
steps:
  - id: build
    run: echo '{"image":"v1"}'
    output_schema:
      type: object
      additionalProperties: false
      properties:
        image: {type: string}
  - id: deploy
    depends: build
    run: echo "${build.output.digest}"
`,
			wantField:   "steps[1].run",
			wantToken:   "${build.output.digest}",
			wantReason:  cmnvalue.ValueReferenceReasonUnknownOutputName,
			wantMessage: "${build.output.digest} in steps[1].run was left unchanged because step build publishes no output.digest.",
		},
		{
			name: "DeclaredOutputName",
			yaml: `
steps:
  - id: build
    run: printf 'image=v1\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: image
  - id: deploy
    depends: build
    run: echo "${build.outputs.iamge}"
`,
			wantField:   "steps[1].run",
			wantToken:   "${build.outputs.iamge}",
			wantReason:  cmnvalue.ValueReferenceReasonUnknownOutputName,
			wantMessage: "${build.outputs.iamge} in steps[1].run was left unchanged because step build publishes no outputs.iamge. Did you mean ${build.outputs.image}?",
		},
		{
			name: "Param",
			yaml: `
params:
  - name: env
    type: string
steps:
  - id: deploy
    run: echo ${params.evn}
`,
			wantField:   "steps[0].run",
			wantToken:   "${params.evn}",
			wantReason:  cmnvalue.ValueReferenceReasonUnknownParamName,
			wantMessage: "${params.evn} in steps[0].run was left unchanged because the DAG declares no param evn. Did you mean ${params.env}?",
		},
		{
			name: "ParamOfClosedSchema",
			yaml: `
params:
  type: object
  additionalProperties: false
  properties:
    region: {type: string}
steps:
  - id: deploy
    run: echo ${params.cluster}
`,
			wantField:   "steps[0].run",
			wantToken:   "${params.cluster}",
			wantReason:  cmnvalue.ValueReferenceReasonUnknownParamName,
			wantMessage: "${params.cluster} in steps[0].run was left unchanged because the DAG declares no param cluster.",
		},
		{
			name: "MissingDependency",
			yaml: `
type: graph
steps:
  - id: a
    run: echo '{"x":1}'
    output: A
  - id: b
    run: echo "${a.output.x}"
`,
			wantField:   "steps[1].run",
			wantToken:   "${a.output.x}",
			wantReason:  cmnvalue.ValueReferenceReasonMissingDependency,
			wantMessage: "${a.output.x} in steps[1].run was left unchanged because step b does not depend on step a. Add a to its depends.",
		},
		{
			name: "MissingDependencyInForeachBody",
			yaml: `
steps:
  - id: a
    run: echo hi
    output: A
  - id: fan
    foreach:
      items: [1, 2]
      steps:
        - id: child
          run: echo "${a.output}"
`,
			wantField:   "steps[1].foreach.steps[0].run",
			wantToken:   "${a.output}",
			wantReason:  cmnvalue.ValueReferenceReasonMissingDependency,
			wantMessage: "${a.output} in steps[1].foreach.steps[0].run was left unchanged because step fan does not depend on step a. Add a to its depends.",
		},
		{
			name: "LaterStep",
			yaml: `
type: chain
steps:
  - id: first
    run: echo "${second.output}"
  - id: second
    run: echo hi
    output: X
`,
			wantField:   "steps[0].run",
			wantToken:   "${second.output}",
			wantReason:  cmnvalue.ValueReferenceReasonMissingDependency,
			wantMessage: "${second.output} in steps[0].run was left unchanged because step second runs after step first.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result, err := spec.LoadYAMLWithResult(context.Background(), []byte(tt.yaml), spec.WithoutEval())
			require.NoError(t, err)
			assert.Equal(t, []cmnvalue.ValueReferenceNotice{{
				Message:   tt.wantMessage,
				FieldPath: tt.wantField,
				Token:     tt.wantToken,
				Reason:    tt.wantReason,
				Class:     cmnvalue.NoticeClassDefect,
			}}, result.ValueReferenceNotices)
		})
	}
}

// Text that a run may resolve, or that another interpreter owns, is no defect.
func TestNoMistypedReferenceNotice(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		yaml string
	}{
		{
			// A dotenv entry may hold the JSON that ${config.output} reads.
			name: "UnknownNameFarFromStepID",
			yaml: `
steps:
  - id: build
    run: echo "${config.output}"
`,
		},
		{
			name: "NameBoundToEnv",
			yaml: `
env:
  - biuld: '{"output":"x"}'
steps:
  - id: build
    run: echo hi
  - id: deploy
    depends: build
    run: echo "${biuld.output}"
`,
		},
		{
			// The unbraced and the escaped form belong to the shell.
			name: "ShellText",
			yaml: `
steps:
  - id: build
    run: echo hi
  - id: deploy
    run: echo $biuld.output \${biuld.output} $build.output
`,
		},
		{
			name: "VerbatimScript",
			yaml: "steps:\n" +
				"  - id: result\n" +
				"    run: echo hi\n" +
				"  - id: render\n" +
				"    action: js.run\n" +
				"    with:\n" +
				"      script: |\n" +
				"        const results = { output: 1 };\n" +
				"        return `${results.output} ${result.output}`;\n",
		},
		{
			name: "ForeachBodyStep",
			yaml: `
steps:
  - id: fetch
    run: echo hi
  - id: fan
    foreach:
      items: [1]
      steps:
        - id: fetch1
          run: echo hi
          output: X
        - id: use
          depends: fetch1
          run: echo "${fetch1.output}"
`,
		},
		{
			// The variable of the body step holds the JSON that use reads.
			name: "ForeachBodyOutputNamedLikeStep",
			yaml: `
steps:
  - id: build
    run: echo hi
  - id: fan
    foreach:
      items: [1]
      steps:
        - id: inspect
          run: ./inspect.sh
          output: build
        - id: use
          depends: inspect
          run: echo "${build.outputs.image}"
`,
		},
		{
			// String-form output may hold any JSON.
			name: "StringOutputField",
			yaml: `
steps:
  - id: build
    run: ./build.sh
    output: X
  - id: deploy
    depends: build
    run: echo "${build.output.nope}"
`,
		},
		{
			name: "OpenSchemaField",
			yaml: `
steps:
  - id: build
    run: ./build.sh
    output_schema:
      type: object
      properties:
        image: {type: string}
  - id: deploy
    depends: build
    run: echo "${build.output.nope}"
`,
		},
		{
			name: "TransitiveDependency",
			yaml: `
steps:
  - id: a
    run: echo hi
    output: A
  - id: b
    depends: a
    run: echo hi
  - id: c
    depends: b
    run: echo "${a.output}"
`,
		},
		{
			name: "InferredDependency",
			yaml: `
steps:
  - id: a
    run: ./a.sh
    outputs:
      - name: x
  - id: b
    run: echo "${steps.a.outputs.x} ${a.exit_code}"
`,
		},
		{
			name: "HandlerReadsEveryStep",
			yaml: `
steps:
  - id: a
    run: echo hi
handler_on:
  exit:
    run: echo "${a.exit_code}"
`,
		},
		{
			// A run orders use after make, and so after list, because the file
			// that use reads is the one that make writes.
			name: "BuildPathDependency",
			yaml: `
type: build
working_dir: /tmp
steps:
  - id: list
    run: ls
    output: FILES
  - id: make
    depends: list
    run: echo hi > a.txt
    outputs:
      - name: file
        path: a.txt
  - id: use
    inputs:
      - name: file
        path: a.txt
    run: echo "${list.output}"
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

// A param that a run may pass without the DAG listing it stays runtime-only,
// so validation does not report it by default.
func TestUnlistedParamStaysRuntimeOnly(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		yaml string
		base string
	}{
		{
			name: "NoDeclaredParams",
			yaml: `
steps:
  - run: echo ${params.region}
`,
		},
		{
			name: "OpenSchema",
			yaml: `
params:
  type: object
  additionalProperties: true
  properties:
    region: {type: string}
steps:
  - run: echo ${params.regoin}
`,
		},
		{
			name: "PatternSchema",
			yaml: `
params:
  type: object
  additionalProperties: false
  properties:
    region: {type: string}
  patternProperties:
    "^x_": {type: string}
steps:
  - run: echo ${params.x_region}
`,
		},
		{
			name: "WebhookPayload",
			yaml: `
params:
  - name: region
    default: tokyo
steps:
  - run: echo '${params.WEBHOOK_PAYLOAD}'
`,
		},
		{
			name: "BaseConfigParam",
			base: "params:\n  - name: site\n    type: string\n",
			yaml: `
params:
  - name: region
    default: tokyo
steps:
  - run: echo ${params.site}
`,
		},
		{
			// The closed params of a base config say nothing about a DAG that
			// takes any param.
			name: "OpenSchemaOverBaseConfigParams",
			base: "params:\n  - name: site\n    type: string\n",
			yaml: `
params:
  type: object
  additionalProperties: true
  properties:
    region: {type: string}
steps:
  - run: echo ${params.sites}
`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			result, err := spec.LoadYAMLWithResult(context.Background(), []byte(tt.yaml),
				spec.WithoutEval(), spec.WithBaseConfigContent([]byte(tt.base)))
			require.NoError(t, err)
			require.Len(t, result.ValueReferenceNotices, 1)
			assert.Equal(t, cmnvalue.NoticeClassRuntimeOnly, result.ValueReferenceNotices[0].Class)
		})
	}
}

// A load that evaluates env reports the reference as the env resolves, and
// each document of a file is checked against its own params.
func TestMistypedParamInEvaluatedEnv(t *testing.T) {
	t.Parallel()

	result, err := spec.LoadYAMLWithResult(context.Background(), []byte(`
name: main
params:
  - name: region
    default: tokyo
env:
  - TARGET: ${params.regoin}
steps:
  - run: echo "$TARGET"
---
name: child
params:
  - name: site
    type: string
env:
  - FIRST: ok
  - SITE: ${params.site}
steps:
  - run: echo "$SITE"
`))
	require.NoError(t, err)

	classes := make(map[string]cmnvalue.ValueReferenceNoticeClass)
	for _, notice := range result.ValueReferenceNotices {
		classes[notice.Token] = notice.Class
	}
	assert.Equal(t, map[string]cmnvalue.ValueReferenceNoticeClass{
		"${params.regoin}": cmnvalue.NoticeClassDefect,
		"${params.site}":   cmnvalue.NoticeClassRuntimeOnly,
	}, classes)
}
