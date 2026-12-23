// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package schema

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A sandbox name with references is refused only when no values of them can
// make it a valid name, as the parser refuses it.
func TestDAGSchemaSandboxName(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	described := func(name string) string {
		return "steps:\n  - run: ls\n    sandbox: {image: 'node:22', name: '" + name + "'}\n"
	}
	named := func(name string) string { return "steps:\n  - run: ls\n    sandbox: '" + name + "'\n" }

	for _, name := range []string{"dev", "dev-1", "${params.env}", "web-${params.env}", "${A}-$B-x", "a$1"} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, described(name))), name)
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, named(name))), name)
	}
	for _, name := range []string{"Dev", "-dev", "Bad Name_$", "$", "dev_${params.env}", "-${params.env}", "Dev-${params.env}"} {
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, described(name))), name)
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, named(name))), name)
	}
}
