// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package coordinator

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	coordinatorv1 "github.com/dagucloud/dagu/v2/proto/coordinator/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// agentStreamChunks returns the chunks of the upload uploadID of order: one
// chunk for each part, then the final chunk when final is set.
func agentStreamChunks(uploadID string, order uint64, final bool, parts ...string) []*coordinatorv1.LogChunk {
	var chunks []*coordinatorv1.LogChunk
	add := func(data string, last bool) {
		chunks = append(chunks, &coordinatorv1.LogChunk{
			DagName: "release", DagRunId: "run-1", AttemptId: "attempt-1", StepName: "review",
			StreamType: coordinatorv1.LogStreamType_LOG_STREAM_TYPE_AGENT_STREAM,
			UploadId:   uploadID, UploadOrder: order, Data: []byte(data), IsFinal: last,
		})
	}
	for _, part := range parts {
		add(part, false)
	}
	if final {
		add("", true)
	}
	return chunks
}

// The coordinator adds a record of a stream file at its final chunk, whole
// and in order. An upload whose stream ends first adds nothing and leaves no
// staged file. An upload that arrives again after it was added is not added
// twice, an upload that arrives after a later one is refused, and a commit
// that stopped halfway is cut away by the next one.
func TestLogHandler_AgentStreamUploads(t *testing.T) {
	t.Parallel()
	logDir, stageDir := t.TempDir(), t.TempDir()
	file := filepath.Join(logDir, "release", "run-1", "attempt-1", "review.stdout.log.stream.jsonl")
	send := func(chunks []*coordinatorv1.LogChunk) error {
		h := newLogHandler(logDir)
		h.stageDir = stageDir
		defer h.Close(context.Background())
		return h.handleStream(&mockStreamLogsServer{chunks: chunks, ctx: context.Background()})
	}
	content := func() string {
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		return string(data)
	}

	require.NoError(t, send(agentStreamChunks("u1", 1, true, "{\"n\":", "1}\n")))
	require.NoError(t, send(agentStreamChunks("u2", 2, false, "{\"n\":2,\"cut\":true}\n")))
	assert.Equal(t, "{\"n\":1}\n", content(), "an upload cut before its final chunk adds nothing")
	entries, err := os.ReadDir(stageDir)
	require.NoError(t, err)
	assert.Empty(t, entries, "the cut upload leaves no staged file")

	require.NoError(t, send(agentStreamChunks("u2", 2, true, "{\"n\":2}\n")))
	require.NoError(t, send(agentStreamChunks("u2", 2, true, "{\"n\":2}\n")))
	assert.Equal(t, "{\"n\":1}\n{\"n\":2}\n", content(), "an upload sent again is added once")

	// A commit that wrote its record and stopped before its commit record.
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString("{\"n\":3,\"halfway\"")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	require.NoError(t, send(agentStreamChunks("u3", 3, true, "{\"n\":3}\n")))
	assert.Equal(t, "{\"n\":1}\n{\"n\":2}\n{\"n\":3}\n", content())

	// A stream of an earlier upload that ends late, after a later record.
	require.ErrorContains(t, send(agentStreamChunks("late", 2, true, "{\"late\":true}\n")), "a later record of the agent stream was added already")
	assert.Equal(t, "{\"n\":1}\n{\"n\":2}\n{\"n\":3}\n", content())

	chunk := agentStreamChunks("u4", 4, false, "x")[0]
	chunk.SetByteOffset(0)
	require.Error(t, send([]*coordinatorv1.LogChunk{chunk}), "an agent stream chunk takes no byte offset")
}

// At start, the coordinator removes the uploads that an earlier process
// staged, and nothing else.
func TestRemoveStagedAgentStreams(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	staged := filepath.Join(dir, agentStreamStagePrefix+"123")
	other := filepath.Join(dir, "dagu-agent-stream-123")
	for _, path := range []string{staged, other} {
		require.NoError(t, os.WriteFile(path, []byte("{}\n"), 0o600))
	}
	removeStagedAgentStreams(context.Background(), dir)
	assert.NoFileExists(t, staged)
	assert.FileExists(t, other)
}
