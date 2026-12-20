// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

// memoryConversations keeps one conversation in memory.
type memoryConversations struct {
	mu     sync.Mutex
	name   string
	files  map[string][]byte
	active *dagrun.ActiveTurn
	turns  []dagrun.ConversationTurn
	nextID int
}

func (s *memoryConversations) Open(_ context.Context, _ ir.DAGRunRef, name string) (dagrun.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files == nil {
		s.name, s.files = name, map[string][]byte{}
	}
	if name != s.name {
		return nil, io.ErrUnexpectedEOF
	}
	return s, nil
}

func (s *memoryConversations) headLocked() dagrun.ConversationHead {
	head := dagrun.ConversationHead{Turns: len(s.turns), Active: s.active}
	for _, name := range slices.Sorted(maps.Keys(s.files)) {
		sum := sha256.Sum256(s.files[name])
		head.Files = append(head.Files, dagrun.ConversationFile{Name: name, Size: int64(len(s.files[name])), SHA256: hex.EncodeToString(sum[:])})
	}
	return head
}

func (s *memoryConversations) Head(context.Context) (dagrun.ConversationHead, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.headLocked(), nil
}

func (s *memoryConversations) StartTurn(ctx context.Context, req dagrun.StartTurnRequest) (dagrun.ConversationHead, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active != nil {
		stale, err := req.Stale(ctx, *s.active)
		if err != nil || !stale {
			return dagrun.ConversationHead{}, dagrun.ErrConversationBusy
		}
	}
	s.nextID++
	s.active = &dagrun.ActiveTurn{ID: strings.Repeat("t", s.nextID), DAGRun: req.DAGRun, AttemptID: req.AttemptID, Step: req.Step, StartedAt: time.Now()}
	return s.headLocked(), nil
}

func (s *memoryConversations) ReadFiles(_ context.Context, fn func(dagrun.ConversationFile, io.Reader) error) (dagrun.ConversationHead, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	head := s.headLocked()
	for _, file := range head.Files {
		if err := fn(file, bytes.NewReader(s.files[file.Name])); err != nil {
			return head, err
		}
	}
	return head, nil
}

func (s *memoryConversations) KeepTurn(_ context.Context, req dagrun.KeepTurnRequest) (dagrun.ConversationHead, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil || s.active.ID != req.TurnID {
		return dagrun.ConversationHead{}, dagrun.ErrTurnNotActive
	}
	for _, file := range req.Files {
		data, err := io.ReadAll(file.Data)
		if err != nil {
			return dagrun.ConversationHead{}, err
		}
		if file.Append {
			data = append(slices.Clone(s.files[file.Name]), data...)
		}
		s.files[file.Name] = data
	}
	turn := req.Turn
	turn.Number, turn.TurnID, turn.Step = len(s.turns)+1, req.TurnID, s.active.Step
	s.turns = append(s.turns, turn)
	s.active = nil
	return s.headLocked(), nil
}

func (s *memoryConversations) ReleaseTurn(_ context.Context, turnID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil || s.active.ID != turnID {
		return dagrun.ErrTurnNotActive
	}
	s.active = nil
	return nil
}

func (s *memoryConversations) Turns(context.Context) ([]dagrun.ConversationTurn, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.turns), nil
}

// file returns the stored file name of the conversation.
func (s *memoryConversations) file(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.files[name])
}

// chatTurnRun is a turn of the agent.run chat step of the fake claude in
// the run of the conversations store, answering message, or the step's
// prompt for nil.
func chatTurnRun(t *testing.T, store *memoryConversations, message *ir.ChatMessage) *cliRun {
	t.Helper()
	step := agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Plan the release."})
	step.Chat = true
	run, err := setUpStep(t, "claude", step, nil, runtime.WithConversations(store))
	require.NoError(t, err)
	if message != nil {
		run.exec.(executor.ChatTurnAware).SetChatMessage(*message)
	}
	return run
}

// conversationDir returns the folder where the CLI of a turn that runs
// with env reads its conversation.
func conversationDir(t *testing.T, run *cliRun, env map[string]string) string {
	t.Helper()
	var environ []string
	for key, value := range env {
		environ = append(environ, key+"="+value)
	}
	cli, ok := agentcli.Lookup("claude")
	require.True(t, ok)
	placement, err := cli.Conversation.Place(environ, strings.TrimSpace(run.file(t, "pwd")))
	require.NoError(t, err)
	return placement.Dir
}

// argAfter returns the argument after flag in args, or "".
func argAfter(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

const claudeResult = `{"type":"result","subtype":"success","is_error":false,"result":"Ship it."}`

// A turn of a chat step starts the conversation, a later turn resumes it
// with the files of the earlier turns where the CLI reads them, and the
// store keeps what each turn appended. No file of the conversation stays in
// the CLI's folder after a turn.
func TestAgentChatTurns(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}

	first := chatTurnRun(t, store, nil)
	env, done := first.start(t, first.ctx)
	args := strings.Split(strings.TrimSpace(first.file(t, "args")), "\n")
	assert.NotContains(t, args, "--no-session-persistence")
	id := argAfter(args, "--session-id")
	require.NotEmpty(t, id)
	assert.Equal(t, "Plan the release.", argAfter(args, "-p"))
	dir := conversationDir(t, first, env)
	transcript := filepath.Join(dir, id+".jsonl")
	require.NoError(t, os.WriteFile(transcript, []byte("turn 1\n"), 0o600))
	first.finish(t, claudeResult, "0")
	require.NoError(t, <-done)
	assert.NoFileExists(t, transcript)

	second := chatTurnRun(t, store, &ir.ChatMessage{Content: "Add the changelog.", By: "alice"})
	env, done = second.start(t, second.ctx)
	args = strings.Split(strings.TrimSpace(second.file(t, "args")), "\n")
	assert.Equal(t, id, argAfter(args, "--resume"))
	assert.Equal(t, "Add the changelog.", argAfter(args, "-p"))
	transcript = filepath.Join(conversationDir(t, second, env), id+".jsonl")
	data, err := os.ReadFile(transcript)
	require.NoError(t, err)
	assert.Equal(t, "turn 1\n", string(data), "the turn reads the files of the earlier turn")
	f, err := os.OpenFile(transcript, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString("turn 2\n")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	second.finish(t, claudeResult, "0")
	require.NoError(t, <-done)
	assert.NoFileExists(t, transcript)

	assert.Equal(t, "turn 1\nturn 2\n", store.file(id+".jsonl"))
	turns, err := store.Turns(context.Background())
	require.NoError(t, err)
	require.Len(t, turns, 2)
	assert.Equal(t, dagrun.TurnPromptStep, turns[0].PromptSource)
	assert.Equal(t, "Ship it.", turns[0].Reply)
	assert.Equal(t, dagrun.TurnPromptMessage, turns[1].PromptSource)
	assert.Equal(t, "alice", turns[1].Sender)
	assert.Equal(t, "Add the changelog.", turns[1].Prompt)
}

// A turn that the step's timeout ends keeps nothing, and the retry runs
// from the head, the files of the turns before it.
func TestAgentChatKilledTurn(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}
	first := chatTurnRun(t, store, nil)
	env, done := first.start(t, first.ctx)
	id := argAfter(strings.Split(strings.TrimSpace(first.file(t, "args")), "\n"), "--session-id")
	require.NoError(t, os.WriteFile(filepath.Join(conversationDir(t, first, env), id+".jsonl"), []byte("turn 1\n"), 0o600))
	first.finish(t, claudeResult, "0")
	require.NoError(t, <-done)

	killed := chatTurnRun(t, store, &ir.ChatMessage{Content: "Rewrite it."})
	ctx, cancel := context.WithCancel(killed.ctx)
	env, done = killed.start(t, ctx)
	transcript := filepath.Join(conversationDir(t, killed, env), id+".jsonl")
	require.NoError(t, os.WriteFile(transcript, []byte("rewritten\n"), 0o600))
	cancel()
	require.Error(t, <-done)
	assert.NoFileExists(t, transcript)

	retry := chatTurnRun(t, store, &ir.ChatMessage{Content: "Rewrite it."})
	env, done = retry.start(t, retry.ctx)
	data, err := os.ReadFile(filepath.Join(conversationDir(t, retry, env), id+".jsonl"))
	require.NoError(t, err)
	assert.Equal(t, "turn 1\n", string(data), "the retry runs from the head")
	retry.finish(t, claudeResult, "0")
	require.NoError(t, <-done)
	turns, err := store.Turns(context.Background())
	require.NoError(t, err)
	assert.Len(t, turns, 2)
}

// A harness.run chat step runs its turn with the arguments of the adapter
// after its own, and leaves no file of the conversation in the user's
// config directory of the CLI, which outlives the turn.
func TestHarnessChatTurn(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}
	configDir := t.TempDir()
	run, err := setUpStep(t, "claude", ir.Step{
		Name:           "review",
		Chat:           true,
		Commands:       []ir.CommandEntry{{Command: "Review."}},
		ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "claude"}},
	}, nil, runtime.WithConversations(store), runtime.WithEnvVars("CLAUDE_CONFIG_DIR="+configDir, "CLAUDE_CODE_RESUME_FROM_SESSION=other"))
	require.NoError(t, err)
	env, done := run.start(t, run.ctx)
	assert.NotContains(t, env, "CLAUDE_CODE_RESUME_FROM_SESSION")
	args := strings.Split(strings.TrimSpace(run.file(t, "args")), "\n")
	id := argAfter(args, "--session-id")
	require.NotEmpty(t, id)
	dir := conversationDir(t, run, env)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, id, "subagents"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte("turn 1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, id, "subagents", "a.jsonl"), []byte("sub\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(run.out, "stream"), []byte("Looks good.\n"), 0o600))
	run.exit(t, "0")
	require.NoError(t, <-done)

	assert.Equal(t, "Looks good.\n", run.stdout.String())
	assert.Equal(t, "turn 1\n", store.file(id+".jsonl"))
	assert.Equal(t, "sub\n", store.file(id+"/subagents/a.jsonl"))
	turns, err := store.Turns(context.Background())
	require.NoError(t, err)
	require.Len(t, turns, 1)
	assert.Equal(t, "Looks good.\n", turns[0].Reply)
	assert.Equal(t, id, turns[0].SessionID)
	entries, err := os.ReadDir(filepath.Join(configDir, "projects"))
	require.NoError(t, err)
	assert.Empty(t, entries, "no file of the conversation stays in the config directory")
}
