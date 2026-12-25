// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package schema

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// The name of a sandbox object is checked as the loader checks it: a name
// with a reference only once it resolves. The string form is literal.
func TestDAGSchemaSandboxName(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	validate := func(sandbox string) error {
		return resolved.Validate(mustParseYAMLDocument(t, "steps:\n  - run: ls\n    sandbox: "+sandbox+"\n"))
	}
	described := func(name string) string { return "{image: 'node:22', name: '" + name + "'}" }
	named := func(name string) string { return "'" + name + "'" }

	for _, name := range []string{"dev", "dev-1"} {
		require.NoError(t, validate(described(name)), name)
		require.NoError(t, validate(named(name)), name)
	}
	for _, name := range []string{"${params.env}", "Dev_${params.env}", "a$1"} {
		require.NoError(t, validate(described(name)), name)
		require.Error(t, validate(named(name)), name)
	}
	for _, name := range []string{"Dev", "-dev", "Bad Name_$", "$"} {
		require.Error(t, validate(described(name)), name)
		require.Error(t, validate(named(name)), name)
	}
}

// The memory of a sandbox is at least 64MiB, as the loader checks it.
func TestDAGSchemaSandboxMemory(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	validate := func(memory string) error {
		return resolved.Validate(mustParseYAMLDocument(t, "steps:\n  - run: ls\n    sandbox: {image: 'node:22', memory: "+memory+"}\n"))
	}
	for _, memory := range []string{"64MiB", "70MiB", "100MiB", "4096MiB", "1GiB"} {
		require.NoError(t, validate(memory), memory)
	}
	for _, memory := range []string{"63MiB", "6MiB", "10MiB", "0GiB", "64MB"} {
		require.Error(t, validate(memory), memory)
	}
}

// true is an object without keys, and an object needs no image, on a DAG and
// on a step. false runs a step on the host, and is not valid on a DAG.
func TestDAGSchemaSandboxForms(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	for _, doc := range []string{
		"sandbox: true\nsteps:\n  - run: ls\n",
		"sandbox: {name: dev}\nsteps:\n  - run: ls\n    sandbox: true\n  - run: ls\n    sandbox: false\n",
		"steps:\n  - run: ls\n    sandbox: {network: ['*', 'host.internal:5432']}\n",
	} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, doc)), doc)
	}
	require.Error(t, resolved.Validate(mustParseYAMLDocument(t, "sandbox: false\nsteps:\n  - run: ls\n")))
}

// Each example of the field is valid on a step.
func TestDAGSchemaSandboxExamples(t *testing.T) {
	t.Parallel()

	var schema struct {
		Definitions struct {
			Sandbox struct {
				Examples []any `json:"examples"`
			} `json:"sandbox"`
		} `json:"definitions"`
	}
	require.NoError(t, json.Unmarshal(DAGSchemaJSON, &schema))
	examples := schema.Definitions.Sandbox.Examples
	require.NotEmpty(t, examples)
	resolved := mustResolveDAGSchema(t)
	for _, example := range examples {
		doc := map[string]any{"steps": []any{map[string]any{"run": "ls", "sandbox": example}}}
		require.NoError(t, resolved.Validate(doc), "%v", example)
	}
}
