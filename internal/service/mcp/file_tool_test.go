// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"
	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/gitsync"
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
// is refused, with the hash of its read and without a hash, by a preview as
// by an apply. Nothing is written or deleted.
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
		for _, mode := range []string{changeModePreview, changeModeApply} {
			t.Run(name+"/"+mode, func(t *testing.T) {
				call := maps.Clone(args)
				call["mode"] = mode
				result := callTool(t, ctx, session, toolChange, call)
				require.True(t, result.IsError, structuredJSON(t, result))
				output := structuredMap(t, result)
				assert.Equal(t, changeErrorConflict, output["code"])
				assert.Contains(t, output["message"], "dagu_read target=file")
				assert.Equal(t, "scripts/load.sh", output["path"])
			})
		}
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

// A new file that Dagu will load as a DAG gets the checks and the warnings of
// upsert_dag in the preview and the apply, and one with an error is not
// written.
func TestFileChangeChecksNewDAG(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := newSyncToolTest(t)
	session := connectTestClient(t, ctx, NewServer(env.api))
	// The files API loads it as a DAG; upsert_dag refuses its name field.
	invalid := "name: legacy\nsteps:\n  - run: echo hi\n"
	warned := "schedule:\n  stop:\n    - expression: \"15 * * * *\"\n      profile: zeta\nsteps:\n  - run: echo ok\n"

	for _, mode := range []string{changeModePreview, changeModeApply} {
		result := callTool(t, ctx, session, toolChange, map[string]any{
			"type": changeTypeUpsertFile, "path": "report.yaml", "mode": mode, "content": invalid,
		})
		require.False(t, result.IsError, structuredJSON(t, result))
		output := structuredMap(t, result)
		assert.Equal(t, false, output["valid"], mode)
		assert.Equal(t, false, output["applied"], mode)
		assert.Equal(t, "report", output["dagName"], mode)
		assert.NotEmpty(t, output["errors"], mode)

		result = callTool(t, ctx, session, toolChange, map[string]any{
			"type": changeTypeUpsertFile, "path": "nightly.yaml", "mode": mode, "content": warned,
		})
		require.False(t, result.IsError, structuredJSON(t, result))
		output = structuredMap(t, result)
		assert.Equal(t, true, output["valid"], mode)
		assert.Equal(t, mode == changeModeApply, output["applied"], mode)
		assert.Equal(t, "nightly", output["dagName"], mode)
		assert.NotEmpty(t, output["warnings"], mode)
	}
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
		{"UpsertWithoutContent", `{"type":"upsert_file","path":"scripts/load.sh"}`, changeFieldContent, "content"},
		{"UpsertNullContent", `{"type":"upsert_file","path":"scripts/load.sh","content":null}`, changeFieldContent, "content"},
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

// A client that reads only the text of a result gets the file and its hash
// from a read, and the new hash and the git items from a change, whose text
// leaves out the file.
func TestFileToolsAnswerInText(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := newSyncToolTest(t)
	session := connectTestClient(t, ctx, NewServer(env.api))
	script := "#!/bin/sh\necho load\n"

	changed := callTool(t, ctx, session, toolChange, map[string]any{
		"type": changeTypeUpsertFile, "path": "scripts/load.sh", "content": script, "mode": changeModeApply,
	})
	require.False(t, changed.IsError, structuredJSON(t, changed))
	text := resultText(t, changed)
	assert.Contains(t, text, sha256Hex(script))
	assert.Contains(t, text, `"scripts/load.sh"`)
	assert.Contains(t, text, gitItems(t, changed)[0]["revision"])
	assert.NotContains(t, text, "echo load")

	read := callTool(t, ctx, session, toolRead, map[string]any{"target": readTargetFile, "path": "scripts/load.sh"})
	require.False(t, read.IsError, structuredJSON(t, read))
	text = resultText(t, read)
	assert.Contains(t, text, sha256Hex(script))
	assert.Contains(t, text, `echo load`)
}

// The errors of a DAG file can quote its text, so the agent gets them and the
// audit log does not.
func TestFileChangeKeepsTextOutOfAudit(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	env := newSyncToolTest(t)
	session := connectTestClient(t, ctx, NewServer(env.api))
	env.audit.entries = nil

	result := callTool(t, ctx, session, toolChange, map[string]any{
		"type": changeTypeUpsertFile, "path": "report.yaml", "mode": changeModeApply,
		"content": "env:\n  API_TOKEN: secret-one\n  API_TOKEN: secret-two\nsteps:\n  - run: echo hi\n",
	})

	require.False(t, result.IsError, structuredJSON(t, result))
	assert.Contains(t, structuredJSON(t, result), "secret-one")
	require.NotEmpty(t, env.audit.entries)
	for _, entry := range env.audit.entries {
		assert.NotContains(t, entry.Details, "secret-one", entry.Action)
	}
}

// A git item of the file that is not as the change left it is somebody
// else's edit, so the result names no item to publish.
func TestPinFileReceiptLeavesOutOtherEdit(t *testing.T) {
	t.Parallel()

	written := sha256Hex("echo agent\n")
	tests := map[string]struct {
		revision string
		pinned   bool
	}{
		"Written":           {revision: "sha256:" + written, pinned: true},
		"WrittenExecutable": {revision: "sha256:" + written + "+x", pinned: true},
		"OtherEdit":         {revision: "sha256:" + sha256Hex("echo person\n")},
		"Deleted":           {revision: gitsync.RevisionDeleted},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			items := []map[string]any{{"id": "scripts/load.sh", "revision": tt.revision, "status": "untracked"}}

			git := pinFileReceipt(map[string]any{"items": items}, "scripts/load.sh", writtenRevision(written))

			if tt.pinned {
				assert.Equal(t, map[string]any{"items": items}, git)
				return
			}
			assert.NotContains(t, git, "items")
			assert.Contains(t, git["error"], "dagu_read target=file")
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

// resultText returns the text of result.
func resultText(t *testing.T, result *mcpsdk.CallToolResult) string {
	t.Helper()
	require.NotEmpty(t, result.Content)
	text, ok := result.Content[0].(*mcpsdk.TextContent)
	require.True(t, ok)
	return text.Text
}

func sha256Hex(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}
