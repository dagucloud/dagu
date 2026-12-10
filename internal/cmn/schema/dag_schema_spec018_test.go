// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package schema_test

import (
	"encoding/json"
	"sync"
	"testing"

	dagschema "github.com/dagucloud/dagu/v2/internal/cmn/schema"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestDAGSchemaSpec018ParallelItems(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "flat mapping item is valid",
			spec: `
steps:
  - action: dag.run
    with:
      dag: child
    parallel:
      items:
        - name: alpha
          count: 2
          enabled: true
`,
		},
		{
			name: "nested mapping item value is invalid",
			spec: `
steps:
  - action: dag.run
    with:
      dag: child
    parallel:
      items:
        - nested:
            name: alpha
`,
			wantErr: "steps",
		},
		{
			name: "nested array item value is invalid",
			spec: `
steps:
  - action: dag.run
    with:
      dag: child
    parallel:
      items:
        - nested: [alpha]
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

func TestDAGSchemaSpec018Foreach(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		spec    string
		wantErr string
	}{
		{
			name: "valid foreach body",
			spec: `
steps:
  - id: summarize
    foreach:
      items: [alpha, beta]
      as: episode
      key: ${foreach.episode}
      max_concurrent: 2
      steps:
        - id: write
          run: echo ${foreach.episode}
      collect:
        value: ${steps.write.stdout}
`,
		},
		{
			name: "requires steps",
			spec: `
steps:
  - id: summarize
    foreach:
      items: [alpha]
`,
			wantErr: "steps",
		},
		{
			name: "rejects reserved alias",
			spec: `
steps:
  - id: summarize
    foreach:
      items: [alpha]
      as: key
      steps:
        - run: echo ${foreach.key}
`,
			wantErr: "steps",
		},
		{
			name: "rejects unknown field",
			spec: `
steps:
  - id: summarize
    foreach:
      items: [alpha]
      mode: all
      steps:
        - run: echo ${foreach.item}
`,
			wantErr: "steps",
		},
		{
			name: "rejects non string collect value",
			spec: `
steps:
  - id: summarize
    foreach:
      items: [alpha]
      steps:
        - run: echo ${foreach.item}
      collect:
        value: 1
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

func TestDAGSchemaSpec018DefaultMaxConcurrent(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)

	tests := []struct {
		name    string
		value   string
		wantErr bool
	}{
		{name: "accepts lower bound", value: "1"},
		{name: "accepts upper bound", value: "1000"},
		{name: "rejects zero", value: "0", wantErr: true},
		{name: "rejects above limit", value: "1001", wantErr: true},
		{name: "rejects fraction", value: "1.5", wantErr: true},
		{name: "rejects variable", value: `"${MC}"`, wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			doc := mustParseYAMLDocument(t, "defaults:\n  max_concurrent: "+tt.value+"\nsteps:\n  - run: echo ok\n")
			err := resolved.Validate(doc)
			if !tt.wantErr {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			require.Contains(t, err.Error(), "max_concurrent")
		})
	}
}

// resolvedDAGSchema resolves the DAG schema once: resolving takes seconds
// under the race detector, and a resolved schema only reads its state as it
// validates, so the tests share it.
var resolvedDAGSchema = sync.OnceValues(func() (*jsonschema.Resolved, error) {
	var schema jsonschema.Schema
	if err := json.Unmarshal(dagschema.DAGSchemaJSON, &schema); err != nil {
		return nil, err
	}
	return schema.Resolve(&jsonschema.ResolveOptions{ValidateDefaults: true})
})

func mustResolveDAGSchema(t *testing.T) *jsonschema.Resolved {
	t.Helper()

	resolved, err := resolvedDAGSchema()
	require.NoError(t, err)
	return resolved
}

func mustParseYAMLDocument(t *testing.T, spec string) any {
	t.Helper()

	var doc any
	require.NoError(t, yaml.Unmarshal([]byte(spec), &doc))
	return doc
}
