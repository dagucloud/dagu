// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec022_mcp_change_tool_test

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"

	"github.com/dagucloud/dagu/v3/conformance/mcptest"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"
)

// A file that changed since its read refuses the change, and a new read
// gives the hash that changes it.
func TestChangeFileNeedsHashOfLatestRead(t *testing.T) {
	t.Parallel()
	fixture := newChangeFixture(t)
	path := "scripts/load.sh"

	created := requireFileChanged(t, fixture.session, fileChange("upsert_file", path, "echo one\n", ""))
	require.True(t, requireBool(t, created, "created"))
	read := requireReadFile(t, fixture.session, path)
	require.Equal(t, "echo one\n", read["content"])
	require.Equal(t, sha256Hex("echo one\n"), read["hash"])

	// Somebody else changes the file after this read.
	requireFileChanged(t, fixture.session, fileChange("upsert_file", path, "echo other\n", read["hash"]))

	for _, mode := range []string{"preview", "apply"} {
		change := fileChange("upsert_file", path, "echo agent\n", read["hash"])
		change["mode"] = mode
		result := callChange(t, fixture.session, change)
		require.True(t, result.IsError)
		require.Equal(t, "conflict", mcptest.StructuredMap(t, result)["code"])
	}
	reread := requireReadFile(t, fixture.session, path)
	require.Equal(t, "echo other\n", reread["content"])

	updated := requireFileChanged(t, fixture.session, fileChange("upsert_file", path, "echo agent\n", reread["hash"]))
	require.True(t, requireBool(t, updated, "updated"))
	require.Equal(t, sha256Hex("echo agent\n"), updated["hash"])

	requireFileChanged(t, fixture.session, fileChange("delete_file", path, "", updated["hash"]))
	result := callRead(t, fixture.session, map[string]any{"target": "file", "path": path})
	require.True(t, result.IsError)
	require.Equal(t, "resource_not_found", mcptest.StructuredMap(t, result)["code"])
}

// fileChange returns the arguments of an apply of a file change; an empty
// content or hash is left out.
func fileChange(changeType, path, content string, hash any) map[string]any {
	arguments := map[string]any{"mode": "apply", "type": changeType, "path": path}
	if content != "" {
		arguments["content"] = content
	}
	if hash != "" {
		arguments["hash"] = hash
	}
	return arguments
}

func requireFileChanged(t *testing.T, session *mcpsdk.ClientSession, arguments map[string]any) map[string]any {
	t.Helper()

	result := callChange(t, session, arguments)
	require.False(t, result.IsError)
	output := mcptest.StructuredMap(t, result)
	require.True(t, requireBool(t, output, "applied"))
	return output
}

func requireReadFile(t *testing.T, session *mcpsdk.ClientSession, path string) map[string]any {
	t.Helper()

	result := callRead(t, session, map[string]any{"target": "file", "path": path})
	require.False(t, result.IsError)
	data, ok := mcptest.StructuredMap(t, result)["data"].(map[string]any)
	require.True(t, ok)
	return data
}

func sha256Hex(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}
