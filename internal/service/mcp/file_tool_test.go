// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An agent writes a script and changes the DAG that runs it, then
// publishes the items of both writes in one commit.
func TestFileChangePublishesDAGAndScript(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := newSyncToolTest(t)
	session := connectTestClient(t, ctx, NewServer(env.api))
	script := "#!/bin/sh\necho load\n"
	spec := "steps:\n  - run: ./scripts/load.sh\n"

	added := callTool(t, ctx, session, toolChange, map[string]any{
		"type": changeTypeUpsertFile, "path": "scripts/load.sh", "content": script, "mode": changeModeApply,
	})
	require.False(t, added.IsError, structuredJSON(t, added))
	assert.Equal(t, true, structuredMap(t, added)["created"])
	items := gitItems(t, added)

	read := readFileTarget(t, ctx, session, "etl.yaml")
	assert.Equal(t, "etl", read["dag"])
	changed := callTool(t, ctx, session, toolChange, map[string]any{
		"type": changeTypeUpsertFile, "path": "etl.yaml", "content": spec, "hash": read["hash"], "mode": changeModeApply,
	})
	require.False(t, changed.IsError, structuredJSON(t, changed))
	output := structuredMap(t, changed)
	assert.Equal(t, "etl", output["dagName"])
	assert.Equal(t, sha256Hex(spec), output["hash"])
	items = append(items, gitItems(t, changed)...)
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item["id"].(string)
	}
	assert.Equal(t, []string{"scripts/load.sh", "etl"}, ids)

	published := callTool(t, ctx, session, toolSync, map[string]any{
		"action": syncActionPublish, "items": items, "message": "Load with a script", "mode": syncModeApply,
	})
	require.False(t, published.IsError, structuredJSON(t, published))
	head := env.remoteHead(t)
	assert.Equal(t, []plumbing.Hash{env.baseHead}, head.ParentHashes)
	for path, content := range map[string]string{"scripts/load.sh": script, "etl.yaml": spec} {
		file, err := head.File(path)
		require.NoError(t, err)
		text, err := file.Contents()
		require.NoError(t, err)
		assert.Equal(t, content, text)
	}
}

// An agent reads a script, a person saves it, and the change of the agent
// is refused, with the hash of its read and without a hash. Nothing is
// written or deleted.
func TestFileChangeRefusesStaleHash(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := newSyncToolTest(t)
	session := connectTestClient(t, ctx, NewServer(env.api))
	script := filepath.Join(env.dagsDir, "scripts", "load.sh")
	require.NoError(t, os.MkdirAll(filepath.Dir(script), 0o750))
	require.NoError(t, os.WriteFile(script, []byte("echo one\n"), 0o600))
	read := readFileTarget(t, ctx, session, "scripts/load.sh")
	assert.Equal(t, "echo one\n", read["content"])
	require.NoError(t, os.WriteFile(script, []byte("echo person\n"), 0o600))

	tests := map[string]map[string]any{
		"Upsert":       {"type": changeTypeUpsertFile, "path": "scripts/load.sh", "content": "echo agent\n", "hash": read["hash"]},
		"UpsertNoHash": {"type": changeTypeUpsertFile, "path": "scripts/load.sh", "content": "echo agent\n"},
		"Delete":       {"type": changeTypeDeleteFile, "path": "scripts/load.sh", "hash": read["hash"]},
	}
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			args["mode"] = changeModeApply
			result := callTool(t, ctx, session, toolChange, args)
			require.True(t, result.IsError, structuredJSON(t, result))
			output := structuredMap(t, result)
			assert.Equal(t, changeErrorConflict, output["code"])
			assert.Contains(t, output["message"], "dagu_read target=file")
			assert.Equal(t, "scripts/load.sh", output["path"])
		})
	}
	content, err := os.ReadFile(script)
	require.NoError(t, err)
	assert.Equal(t, "echo person\n", string(content))
}

// A file that a .gitignore ignores is written, and is no item to publish.
func TestFileChangeWritesIgnoredFile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := newSyncToolTest(t)
	session := connectTestClient(t, ctx, NewServer(env.api))
	require.NoError(t, os.WriteFile(filepath.Join(env.dagsDir, ".gitignore"), []byte("out/\n"), 0o600))

	result := callTool(t, ctx, session, toolChange, map[string]any{
		"type": changeTypeUpsertFile, "path": "out/report.csv", "content": "a,b\n", "mode": changeModeApply,
	})

	require.False(t, result.IsError, structuredJSON(t, result))
	assert.Equal(t, true, structuredMap(t, result)["applied"])
	assert.Empty(t, gitItems(t, result))
	content, err := os.ReadFile(filepath.Join(env.dagsDir, "out", "report.csv"))
	require.NoError(t, err)
	assert.Equal(t, "a,b\n", string(content))
}

// A file that Dagu loads as a DAG gets the checks of upsert_dag, and one with
// an error is not written, also with mode=apply.
func TestFileChangeChecksDAG(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := newSyncToolTest(t)
	session := connectTestClient(t, ctx, NewServer(env.api))
	read := readFileTarget(t, ctx, session, "etl.yaml")

	for _, mode := range []string{changeModePreview, changeModeApply} {
		result := callTool(t, ctx, session, toolChange, map[string]any{
			"type": changeTypeUpsertFile, "path": "etl.yaml", "hash": read["hash"], "mode": mode,
			"content": "steps:\n  - run: echo hi\n    retry_polcy: {}\n",
		})
		require.False(t, result.IsError, structuredJSON(t, result))
		output := structuredMap(t, result)
		assert.Equal(t, false, output["valid"], mode)
		assert.Equal(t, false, output["applied"], mode)
		assert.Equal(t, "etl", output["dagName"], mode)
		assert.NotEmpty(t, output["errors"], mode)
	}
	assert.Equal(t, read["content"], readFileTarget(t, ctx, session, "etl.yaml")["content"])
}

// A new file that Dagu would load as a DAG is checked only by the apply,
// which refuses one with an error and writes nothing.
func TestFileChangeRefusesNewInvalidDAG(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := newSyncToolTest(t)
	session := connectTestClient(t, ctx, NewServer(env.api))

	result := callTool(t, ctx, session, toolChange, map[string]any{
		"type": changeTypeUpsertFile, "path": "report.yaml", "mode": changeModeApply,
		"content": "steps:\n  - run: echo hi\n    retry_polcy: {}\n",
	})

	require.True(t, result.IsError, structuredJSON(t, result))
	output := structuredMap(t, result)
	assert.Equal(t, changeErrorInvalidToolInput, output["code"])
	assert.Contains(t, output["message"], "not a valid DAG")
	assert.NoFileExists(t, filepath.Join(env.dagsDir, "report.yaml"))
}

func TestFileChangeInputErrors(t *testing.T) {
	t.Parallel()

	// message is a part of the message that the agent needs.
	tests := []struct {
		name    string
		input   string
		field   string
		message string
	}{
		{"DeleteWithoutHash", `{"type":"delete_file","path":"scripts/load.sh"}`, changeFieldHash, "dagu_read target=file"},
		{"RevisionAsHash", `{"type":"upsert_file","path":"scripts/load.sh","content":"x","hash":"sha256:` + sha256Hex("x") + `"}`, changeFieldHash, "dagu_read target=file"},
		{"EmptyPath", `{"type":"upsert_file","path":" ","content":"x"}`, changeFieldPath, "path"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, changeErr := parseChangeToolInput(json.RawMessage(tt.input))
			require.NotNil(t, changeErr)
			assert.Equal(t, changeErrorInvalidToolInput, changeErr.Code)
			assert.Equal(t, tt.field, changeErr.Field)
			assert.Contains(t, changeErr.Message, tt.message)
			assert.Empty(t, changeErr.WikiPageURI)
		})
	}
}

// readFileTarget reads the file at path of the DAG directory with dagu_read.
func readFileTarget(t *testing.T, ctx context.Context, session *mcpsdk.ClientSession, path string) map[string]any {
	t.Helper()
	result := callTool(t, ctx, session, toolRead, map[string]any{"target": readTargetFile, "path": path})
	require.False(t, result.IsError, structuredJSON(t, result))
	data, ok := structuredMap(t, result)["data"].(map[string]any)
	require.True(t, ok)
	return data
}

func sha256Hex(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}
