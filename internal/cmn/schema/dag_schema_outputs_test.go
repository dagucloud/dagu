// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package schema

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDAGSchemaOutputs(t *testing.T) {
	t.Parallel()
	const steps = "steps:\n  - id: a\n    run: echo ok\n"
	resolved := mustResolveDAGSchema(t)
	for _, outputs := range []string{
		"  summary: ${a.outputs.summary}",
		"  summary: ${steps.a.outputs.summary}",
	} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, "outputs:\n"+outputs+"\n"+steps)), outputs)
	}
	for _, outputs := range []string{
		"  1bad: ${a.outputs.summary}",
		"  summary: literal",
		"  summary: 'x ${a.outputs.summary}'",
		"  summary: ${a.outputs.s.t}",
	} {
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, "outputs:\n"+outputs+"\n"+steps)), outputs)
	}
}

func TestDAGSchemaStepOutputDisplay(t *testing.T) {
	t.Parallel()
	resolved := mustResolveDAGSchema(t)
	for _, tc := range []struct {
		name        string
		declaration string
		valid       bool
	}{
		{"default string", "{name: job_url, display: link}", true},
		{"explicit string", "{name: job_url, type: string, display: link}", true},
		{"without hint", "{name: job_url}", true},
		{"string without hint", "{name: job_url, type: string}", true},
		{"json without hint", "{name: result, type: json}", true},
		{"path without hint", "{name: artifact, path: artifact.txt}", true},
		{"json with hint", "{name: result, type: json, display: link}", false},
		{"path with hint", "{name: artifact, path: artifact.txt, display: link}", false},
		{"type and path", "{name: artifact, type: string, path: artifact.txt}", false},
		{"unsupported hint", "{name: job_url, display: image}", false},
		{"empty hint", "{name: job_url, display: ''}", false},
		{"null hint", "{name: job_url, display: null}", false},
		{"non-string hint", "{name: job_url, display: true}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := mustParseYAMLDocument(t, "steps:\n  - id: submit\n    run: echo ok\n    outputs:\n      - "+tc.declaration+"\n")
			err := resolved.Validate(doc)
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestDAGSchemaStepOutputSchema(t *testing.T) {
	t.Parallel()
	resolved := mustResolveDAGSchema(t)
	for _, tc := range []struct {
		name        string
		declaration string
		valid       bool
	}{
		{"json", "{name: report, type: json, schema: {type: object}}", true},
		{"string", "{name: tag, schema: {type: string}}", true},
		{"path", "{name: artifact, path: artifact.txt, schema: {type: object}}", false},
		{"type, path and schema", "{name: report, type: json, path: report.json, schema: {}}", false},
		{"not an object", "{name: report, type: json, schema: ./report.schema.json}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := mustParseYAMLDocument(t, "steps:\n  - id: check\n    run: echo ok\n    outputs:\n      - "+tc.declaration+"\n")
			err := resolved.Validate(doc)
			if tc.valid {
				require.NoError(t, err)
			} else {
				require.Error(t, err)
			}
		})
	}
}
