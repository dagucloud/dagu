// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package schema

import (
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
