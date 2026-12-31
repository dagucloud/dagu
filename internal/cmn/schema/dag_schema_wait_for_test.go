// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package schema

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDAGSchemaWaitFor(t *testing.T) {
	t.Parallel()

	resolved := mustResolveDAGSchema(t)
	onStep := func(field string) string { return "steps:\n  - run: ls\n    " + field + "\n" }
	inDefaults := func(field string) string { return "defaults:\n  " + field + "\nsteps:\n  - run: ls\n" }

	for _, field := range []string{
		"wait_for: http://files.example.com",
		"wait_for: none",
		"wait_for: [http://files.example.com, 'tcp://db.example.com:5432']",
		"wait_timeout_sec: 0",
		"wait_timeout_sec: 60",
		"on_wait_timeout: fail",
		"on_wait_timeout: skip",
	} {
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, onStep(field))), field)
		require.NoError(t, resolved.Validate(mustParseYAMLDocument(t, inDefaults(field))), field)
	}
	for _, field := range []string{
		"wait_for: {url: http://files.example.com, timeout_sec: 60}",
		"wait_for: []",
		"wait_for: [{url: http://files.example.com}]",
		"wait_timeout_sec: -1",
		"wait_timeout_sec: 1.5",
		"on_wait_timeout: retry",
	} {
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, onStep(field))), field)
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, inDefaults(field))), field)
	}

	// A human.task step cannot wait, so each field of a wait is refused on it.
	for _, field := range []string{"wait_for: none", "wait_timeout_sec: 60", "on_wait_timeout: skip"} {
		spec := "steps:\n  - id: ask\n    action: human.task\n    with: {prompt: ok}\n    " + field + "\n"
		require.Error(t, resolved.Validate(mustParseYAMLDocument(t, spec)), field)
	}
}
