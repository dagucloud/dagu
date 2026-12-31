// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec022_mcp_change_tool_test

import (
	"encoding/json"
	"testing"

	"github.com/dagucloud/dagu/v3/conformance/mcptest"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

func TestChangeToolIdentityAndInputSchema(t *testing.T) {
	t.Parallel()
	server := mcptest.NewServer(t)
	session := server.Connect(t, "")
	ctx := mcptest.Context(t)

	result, err := session.ListTools(ctx, nil)
	require.NoError(t, err)

	var tool *mcpsdk.Tool
	for _, candidate := range result.Tools {
		if candidate.Name == "dagu_change" {
			tool = candidate
			break
		}
	}
	require.NotNil(t, tool)
	require.NotNil(t, tool.Annotations)
	require.NotNil(t, tool.Annotations.DestructiveHint)
	require.True(t, *tool.Annotations.DestructiveHint)
	require.NotNil(t, tool.Annotations.OpenWorldHint)
	require.False(t, *tool.Annotations.OpenWorldHint)

	schema := toolInputSchema(t, tool)
	require.Equal(t, "object", schema["type"])
	require.Equal(t, false, schema["additionalProperties"])

	properties, ok := schema["properties"].(map[string]any)
	require.True(t, ok)
	// Namespaces are always on, so Wiki changes name a namespace, not a workspace.
	for _, field := range []string{"mode", "type", "name", "spec", "newName", "profile", "namespace", "path", "content", "newPath"} {
		property, ok := properties[field].(map[string]any)
		require.True(t, ok)
		require.Equal(t, "string", property["type"])
	}

	// Some MCP clients drop arguments outside a root-level combinator branch, so the schema stays flat.
	for _, combinator := range []string{"oneOf", "anyOf", "allOf"} {
		require.NotContains(t, schema, combinator)
	}
	typeSchema, ok := properties["type"].(map[string]any)
	require.True(t, ok)
	require.ElementsMatch(t, []any{
		"upsert_dag", "rename_dag", "delete_dag", "set_dag_profile", "clear_dag_profile",
		"upsert_wiki_page", "rename_wiki_page", "delete_wiki_page",
		"upsert_skill", "delete_skill", "upsert_skill_file", "delete_skill_file",
		"upsert_file", "delete_file",
	}, requireArray(t, typeSchema, "enum"))
}

func toolInputSchema(t *testing.T, tool *mcpsdk.Tool) map[string]any {
	t.Helper()

	data, err := json.Marshal(tool.InputSchema)
	require.NoError(t, err)
	var schema map[string]any
	require.NoError(t, json.Unmarshal(data, &schema))
	return schema
}
