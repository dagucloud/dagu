// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec

import (
	"encoding/json"
	"sort"
	"testing"

	dagschema "github.com/dagucloud/dagu/v2/internal/cmn/schema"
	"github.com/stretchr/testify/require"
)

func TestDeprecatedSyntaxWarningsDeterministic(t *testing.T) {
	t.Parallel()

	warnings := DeprecatedSyntaxWarnings([]byte(`
step_types:
  greet:
    type: command
steps:
  second:
    type: http
    with:
      url: https://example.com
  first:
    command: echo first
handler_on:
  success:
    script: echo success
  failure:
    command: echo failure
`))

	require.Equal(t, []string{
		"DAG: step_types is deprecated. Use actions.",
		"Step \"first\": command is deprecated. Use run.",
		"Step \"second\": type is deprecated. Use action.",
		"Step \"second\": with is deprecated in legacy execution syntax. Use action with with.",
		"handler_on.failure: command is deprecated. Use run.",
		"handler_on.success: script is deprecated. Use run.",
	}, warnings)
}

func TestDeprecatedSyntaxWarningsStringStepShorthand(t *testing.T) {
	t.Parallel()

	const data = "steps:\n  - echo shorthand\n"
	want := []string{
		"Step \"1\": the string shorthand is deprecated. Use run.",
	}

	require.Equal(t, want, DeprecatedSyntaxWarnings([]byte(data)))
	require.Equal(t, want, DeprecatedSyntaxWarnings([]byte("\xef\xbb\xbf"+data)), "byte order mark")
}

// The list form of tools is deprecated: the warning says so for a with block
// and for an llm block. The key dags gives no warning.
func TestDeprecatedSyntaxWarningsToolsListForm(t *testing.T) {
	t.Parallel()

	warnings := DeprecatedSyntaxWarnings([]byte(`
llm:
  provider: local
  model: m
  tools: [lookup]
steps:
  - id: ask
    action: chat.completion
    with:
      prompt: hi
      tools:
        - lookup
  - id: mapped
    action: chat.completion
    with:
      prompt: hi
      dags:
        - name: lookup
`))

	require.Equal(t, []string{
		"DAG: the list form of tools is deprecated. Use dags.",
		"Step \"ask\": the list form of tools is deprecated. Use dags.",
	}, warnings)
}

// The warning is for the chat steps only: chat.completion and the legacy
// type chat. A custom action or another step type can have its own key tools.
func TestDeprecatedSyntaxWarningsToolsListFormOnChatStepsOnly(t *testing.T) {
	t.Parallel()

	warnings := DeprecatedSyntaxWarnings([]byte(`
steps:
  - id: custom
    action: notify
    with:
      tools: [a]
  - id: legacy
    type: chat
    llm:
      provider: local
      model: m
      tools: [lookup]
    messages:
      - role: user
        content: hi
`))

	require.Equal(t, []string{
		"Step \"legacy\": llm is deprecated. Use action: chat.completion with with.",
		"Step \"legacy\": messages is deprecated. Use action: chat.completion.",
		"Step \"legacy\": type is deprecated. Use action.",
		"Step \"legacy\": the list form of tools is deprecated. Use dags.",
	}, warnings)
}

// The key namespace of a state step is the deprecated name of store, in an
// action step, a padded action, and a legacy step. A custom action can have
// a key namespace of its own.
func TestDeprecatedSyntaxWarningsStateNamespace(t *testing.T) {
	t.Parallel()

	warnings := DeprecatedSyntaxWarnings([]byte(`
steps:
  - id: load
    action: state.get
    with:
      scope: custom
      namespace: orders
      key: cursor
  - id: padded
    action: " state.get "
    with:
      namespace: orders
      key: cursor
  - id: legacy
    type: state
    command: get
    config:
      namespace: orders
      key: cursor
  - id: legacy_with
    type: state
    command: get
    with:
      namespace: orders
      key: cursor
  - id: save
    action: state.set
    with:
      scope: custom
      store: orders
      key: cursor
      value: next
  - id: custom
    action: notify
    with:
      namespace: orders
`))

	require.Equal(t, []string{
		"Step \"load\": with.namespace is deprecated. Use with.store.",
		"Step \"padded\": with.namespace is deprecated. Use with.store.",
		"Step \"legacy\": command is deprecated. Use run.",
		"Step \"legacy\": config is deprecated. Use with.",
		"Step \"legacy\": type is deprecated. Use action.",
		"Step \"legacy\": config.namespace is deprecated. Use config.store.",
		"Step \"legacy_with\": command is deprecated. Use run.",
		"Step \"legacy_with\": type is deprecated. Use action.",
		"Step \"legacy_with\": with is deprecated in legacy execution syntax. Use action with with.",
		"Step \"legacy_with\": with.namespace is deprecated. Use with.store.",
	}, warnings)
}

func TestBuiltinActionNamesMatchDAGSchema(t *testing.T) {
	t.Parallel()

	var schema map[string]any
	require.NoError(t, json.Unmarshal(dagschema.DAGSchemaJSON, &schema))

	definitions, ok := schema["definitions"].(map[string]any)
	require.True(t, ok)
	actionName, ok := definitions["actionName"].(map[string]any)
	require.True(t, ok)
	anyOf, ok := actionName["anyOf"].([]any)
	require.True(t, ok)
	require.NotEmpty(t, anyOf)
	builtin, ok := anyOf[0].(map[string]any)
	require.True(t, ok)
	enumValues, ok := builtin["enum"].([]any)
	require.True(t, ok)

	schemaActions := make([]string, 0, len(enumValues))
	for _, value := range enumValues {
		str, ok := value.(string)
		require.True(t, ok)
		schemaActions = append(schemaActions, str)
	}
	sort.Strings(schemaActions)

	codeActions := make([]string, 0, len(builtinActions))
	for action := range builtinActions {
		codeActions = append(codeActions, action)
	}
	sort.Strings(codeActions)

	require.Equal(t, codeActions, schemaActions)
}
