// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
	"github.com/stretchr/testify/require"
)

func TestStepOutputsDeclarationBuilds(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
name: test
steps:
  - id: build
    run: echo ok
    outputs:
      - name: image_tag
      - name: metadata
        type: json
`), spec.WithoutEval())
	require.NoError(t, err)
	require.Len(t, dag.Steps, 1)
	require.Equal(t, []ir.StepOutputDeclaration{
		{Name: "image_tag", Type: ir.StepDeclaredOutputTypeString},
		{Name: "metadata", Type: ir.StepDeclaredOutputTypeJSON},
	}, dag.Steps[0].Outputs)
}

func TestStepOutputsDeclarationValidation(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		yaml    string
		message string
	}{
		{
			name: "null",
			yaml: `
name: test
steps:
  - id: build
    run: echo ok
    outputs: null
`,
			message: "outputs must be a non-empty sequence",
		},
		{
			name: "empty",
			yaml: `
name: test
steps:
  - id: build
    run: echo ok
    outputs: []
`,
			message: "outputs must be a non-empty sequence",
		},
		{
			name: "missing id",
			yaml: `
name: test
steps:
  - name: build
    run: echo ok
    outputs:
      - name: image_tag
`,
			message: "a step with outputs must define id",
		},
		{
			name: "missing name",
			yaml: `
name: test
steps:
  - id: build
    run: echo ok
    outputs:
      - type: string
`,
			message: "name is required",
		},
		{
			name: "invalid name",
			yaml: `
name: test
steps:
  - id: build
    run: echo ok
    outputs:
      - name: 1invalid
`,
			message: "name must match",
		},
		{
			name: "duplicate name",
			yaml: `
name: test
steps:
  - id: build
    run: echo ok
    outputs:
      - name: image_tag
      - name: image_tag
`,
			message: "duplicate output name",
		},
		{
			name: "unknown field",
			yaml: `
name: test
steps:
  - id: build
    run: echo ok
    outputs:
      - name: image_tag
        value: latest
`,
			message: `unknown field "value"`,
		},
		{
			name: "invalid type",
			yaml: `
name: test
steps:
  - id: build
    run: echo ok
    outputs:
      - name: image_tag
        type: yaml
`,
			message: `type must be "string" or "json"`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			_, err := spec.LoadYAML(
				context.Background(),
				[]byte(tc.yaml),
				spec.WithoutEval(),
			)
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.message)
		})
	}
}

// Mechanisms that publish from captured output declare their names so strict
// step-output references can be validated without running the workflow.
func TestStepCapturedOutputsDeclaration(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		yaml     string
		expected []ir.StepOutputDeclaration
	}{
		{
			name: "output schema",
			yaml: `
steps:
  - id: build
    run: echo ok
    output_schema:
      type: object
      properties:
        image: {type: string}
        meta: {type: object}
`,
			expected: []ir.StepOutputDeclaration{
				{Name: "image", Type: ir.StepDeclaredOutputTypeString, Source: ir.StepDeclaredOutputSourceCapture},
				{Name: "meta", Type: ir.StepDeclaredOutputTypeJSON, Source: ir.StepDeclaredOutputSourceCapture},
			},
		},
		{
			name: "object form output",
			yaml: `
steps:
  - id: build
    run: echo ok
    output:
      image:
        from: stdout
        decode: json
        select: .image
`,
			expected: []ir.StepOutputDeclaration{
				{Name: "image", Source: ir.StepDeclaredOutputSourceCapture},
			},
		},
		{
			name: "stdout outputs fields",
			yaml: `
steps:
  - id: build
    run: echo ok
    stdout:
      outputs:
        fields:
          image: {decode: json, select: .image}
`,
			expected: []ir.StepOutputDeclaration{
				{Name: "image", Source: ir.StepDeclaredOutputSourceCapture},
			},
		},
		{
			name: "stdout outputs field",
			yaml: `
steps:
  - id: build
    run: echo ok
    stdout:
      outputs: image
`,
			expected: []ir.StepOutputDeclaration{
				{Name: "image", Type: ir.StepDeclaredOutputTypeString, Source: ir.StepDeclaredOutputSourceCapture},
			},
		},
		{
			name: "stdout outputs text field",
			yaml: `
steps:
  - id: build
    run: echo ok
    stdout:
      outputs: {field: image, decode: text}
`,
			expected: []ir.StepOutputDeclaration{
				{Name: "image", Type: ir.StepDeclaredOutputTypeString, Source: ir.StepDeclaredOutputSourceCapture},
			},
		},
		{
			name: "stdout outputs json field",
			yaml: `
steps:
  - id: build
    run: echo ok
    stdout:
      outputs: {field: image, decode: json}
`,
			expected: []ir.StepOutputDeclaration{
				{Name: "image", Source: ir.StepDeclaredOutputSourceCapture},
			},
		},
		{
			name: "outputs write values",
			yaml: `
steps:
  - id: build
    action: outputs.write
    with:
      values:
        image: v1
`,
			expected: []ir.StepOutputDeclaration{
				{Name: "image", Source: ir.StepDeclaredOutputSourceCapture},
			},
		},
		{
			name: "custom action output schema",
			yaml: `
actions:
  build.image:
    input_schema: {type: object, additionalProperties: false, properties: {}}
    output_schema:
      type: object
      properties:
        image: {type: string}
    template:
      run: echo ok
steps:
  - id: build
    action: build.image
    with: {}
`,
			expected: []ir.StepOutputDeclaration{
				{Name: "image", Type: ir.StepDeclaredOutputTypeString, Source: ir.StepDeclaredOutputSourceCapture},
			},
		},
		{
			name: "authored declaration wins over derived name",
			yaml: `
steps:
  - id: build
    run: echo ok
    outputs:
      - name: image
    output_schema:
      type: object
      properties:
        image: {type: string}
`,
			expected: []ir.StepOutputDeclaration{
				{Name: "image", Type: ir.StepDeclaredOutputTypeString},
			},
		},
		{
			name: "schema without inline properties declares nothing",
			yaml: `
steps:
  - id: build
    run: echo ok
    output_schema: {}
`,
			expected: nil,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag, err := spec.LoadYAML(context.Background(), []byte("name: test\n"+tc.yaml), spec.WithoutEval())
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)
			require.Equal(t, tc.expected, dag.Steps[0].Outputs)
		})
	}
}

// A step whose published names only a run reveals declares none, so nothing
// claims a contract the build cannot check.
func TestStepCapturedOutputsStayUndeclaredWhenDynamic(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name string
		yaml string
	}{
		{
			name: "stdout outputs decode whole object",
			yaml: `
steps:
  - id: build
    run: echo ok
    stdout:
      outputs:
        decode: json
`,
		},
		{
			name: "output schema without inline properties",
			yaml: `
steps:
  - id: build
    run: echo ok
    output_schema:
      $ref: '#/$defs/result'
      $defs:
        result:
          type: object
          properties:
            image: {type: string}
`,
		},
		{
			name: "unconstrained output schema",
			yaml: `
steps:
  - id: build
    run: echo ok
    output_schema: {}
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dag, err := spec.LoadYAML(context.Background(), []byte("name: test\n"+tc.yaml), spec.WithoutEval())
			require.NoError(t, err)
			require.Len(t, dag.Steps, 1)
			require.Nil(t, dag.Steps[0].Outputs)
		})
	}
}

func TestStepOutputDisplay(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fields, wantError string
	}{
		{"default string", "display: link", ""},
		{"explicit string", "type: string\n        display: link", ""},
		{"unsupported", "display: markdown", "display must be"},
		{"empty", "display: ''", "display must be"},
		{"null", "display: null", "display must be"},
		{"nonstring", "display: true", "display must be"},
		{"json", "type: json\n        display: link", "display requires a string"},
		{"path", "path: artifact.txt\n        display: link", "display requires a string"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(t.Context(), []byte(`
name: test
steps:
  - id: submit
    run: echo ok
    outputs:
      - name: job_url
        `+tc.fields+"\n"), spec.WithoutEval())
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				return
			}
			require.NoError(t, err)
			require.Equal(t, ir.StepOutputDeclaration{
				Name: "job_url", Type: ir.StepDeclaredOutputTypeString, Display: "link",
			}, dag.Steps[0].Outputs[0])
		})
	}
}

func TestStepOutputSchema(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fields, wantError string
	}{
		{"json object", "type: json\n        schema: {type: object, required: [passed]}", ""},
		{"string pattern", "schema: {type: string, pattern: '^v[0-9]+$'}", ""},
		{"string types", "schema: {type: [string, 'null']}", ""},
		{"untyped string", "schema: {minLength: 1}", ""},
		{"string as object", "schema: {type: object}", "schema of a string output must allow a string"},
		{"string as number", "type: string\n        schema: {type: [number, integer]}", "schema of a string output must allow a string"},
		{"string negated", "schema: {not: {type: string}}", "schema of a string output must allow a string"},
		{"string in allOf", "schema: {allOf: [{minLength: 1}, {type: object}]}", "schema of a string output must allow a string"},
		{"string in anyOf", "schema: {anyOf: [{type: number}, {type: boolean}]}", "schema of a string output must allow a string"},
		{"string enum", "schema: {enum: [1, 2]}", "schema of a string output must allow a string"},
		{"string const", "schema: {const: 1}", "schema of a string output must allow a string"},
		{"string anyOf match", "schema: {anyOf: [{type: number}, {type: string}]}", ""},
		{"string enum match", "schema: {enum: [a, 1]}", ""},
		{"string negated pattern", "schema: {not: {type: string, pattern: '^x'}}", ""},
		{"string ref", "schema: {$ref: '#/$defs/value', $defs: {value: {type: number}}}", "schema of a string output must allow a string"},
		{"string ref in anyOf", "schema: {anyOf: [{$ref: '#/$defs/n'}, {$ref: '#/$defs/b'}], $defs: {n: {type: number}, b: {type: boolean}}}", "schema of a string output must allow a string"},
		{"string ref match", "schema: {$ref: '#/$defs/value', $defs: {value: {type: string}}}", ""},
		{"string recursive ref", "schema: {anyOf: [{type: string}, {$ref: '#'}]}", ""},
		{"string repeated ref", "schema: {anyOf: [{$ref: '#/$defs/value'}, {$ref: '#/$defs/value'}], $defs: {value: {type: number}}}", "schema of a string output must allow a string"},
		{"string nested repeated ref", "schema: {allOf: [{$ref: '#/$defs/a'}, {$ref: '#/$defs/a'}], $defs: {a: {anyOf: [{$ref: '#/$defs/n'}, {$ref: '#/$defs/n'}]}, n: {type: number}}}", "schema of a string output must allow a string"},
		{"string negated ref", "schema: {not: {$ref: '#/$defs/s'}, $defs: {s: {type: string}}}", "schema of a string output must allow a string"},
		{"string negated ref pattern", "schema: {not: {$ref: '#/$defs/s'}, $defs: {s: {type: string, pattern: '^x'}}}", ""},
		{"string negated missing ref", "schema: {not: {$ref: '#/$defs/missing'}, $defs: {s: {type: string}}}", "invalid schema"},
		{"string if keyword", "schema: {if: {type: string}, then: {minLength: 1}}", ""},
		{"path", "path: report.json\n        schema: {type: object}", "schema and path cannot be used together"},
		{"reference", "schema: ./report.schema.json", "schema must be an inline JSON Schema object"},
		{"invalid", "type: json\n        schema: {type: 3}", "invalid schema"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(t.Context(), []byte(`
name: test
steps:
  - id: check
    run: echo ok
    outputs:
      - name: report
        `+tc.fields+"\n"), spec.WithoutEval())
			if tc.wantError != "" {
				require.ErrorContains(t, err, tc.wantError)
				return
			}
			require.NoError(t, err)
			require.NotNil(t, dag.Steps[0].Outputs[0].Schema)
		})
	}
}
