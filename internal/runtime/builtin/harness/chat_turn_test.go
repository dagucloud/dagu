// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/agentcli"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
	"github.com/dagucloud/dagu/v3/internal/sandbox/guest"
)

// memoryConversations keeps the one conversation of a run in memory.
type memoryConversations struct {
	mu     sync.Mutex
	name   string
	files  map[string][]byte
	active *dagrun.ActiveTurn
	turns  []dagrun.ConversationTurn
	nextID int
	// session is the session of an agent that keeps its own.
	session *dagrun.ConversationSession
	// onMark, if set, runs while MarkPrompted stores the mark.
	onMark func()
	// onStart, if set, runs before StartTurn starts a turn.
	onStart func()
	// onKeep, if set, runs after KeepTurn kept a turn, and its error is the
	// answer of that call.
	onKeep func() error
	// tries counts the calls of StartTurn.
	tries int
}

func (s *memoryConversations) Open(_ context.Context, name string) (dagrun.Conversation, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.files == nil {
		s.files = map[string][]byte{}
	}
	if s.name == "" {
		s.name = name
	}
	if name != s.name {
		return nil, io.ErrUnexpectedEOF
	}
	return s, nil
}

func (s *memoryConversations) headLocked() dagrun.ConversationHead {
	head := dagrun.ConversationHead{Turns: len(s.turns), Active: s.active, Session: s.session}
	if len(s.turns) > 0 {
		head.LastTurnID = s.turns[len(s.turns)-1].TurnID
	}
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
	s.tries++
	if s.onStart != nil {
		s.onStart()
	}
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

func (s *memoryConversations) tried() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tries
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
	turn.Number, turn.TurnID, turn.DAGRun, turn.Step = len(s.turns)+1, req.TurnID, s.active.DAGRun, s.active.Step
	s.turns = append(s.turns, turn)
	active := *s.active
	s.active = nil
	if s.session != nil && !req.Uncertain {
		s.session = new(s.session.WithAnswer(active, req.Receipt))
	}
	if s.onKeep != nil {
		if err := s.onKeep(); err != nil {
			return dagrun.ConversationHead{}, err
		}
	}
	return s.headLocked(), nil
}

func (s *memoryConversations) MarkPrompted(_ context.Context, turnID, ref string, binding dagrun.SessionBinding, mark dagrun.PromptMark) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.active == nil || s.active.ID != turnID {
		return dagrun.ErrTurnNotActive
	}
	session := dagrun.ConversationSession{Ref: ref, Binding: binding}
	if s.session != nil {
		session.Prompts, session.Receipts = s.session.Prompts, s.session.Receipts
	}
	mark.DAGRun, mark.Step = s.active.DAGRun, s.active.Step
	s.session = new(session.WithPrompt(mark))
	if s.onMark != nil {
		s.onMark()
	}
	return nil
}

func (s *memoryConversations) AckTurnReceipt(_ context.Context, turnID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session != nil {
		s.session = new(s.session.WithoutReceipt(turnID))
	}
	return nil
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

// chatRun prepares a turn of the chat step step of the fake CLI name in
// the run of store, answering message, or the step's prompt for nil.
func chatRun(t *testing.T, store *memoryConversations, name string, step ir.Step, message *ir.ChatMessage, opts ...runtime.ContextOption) *cliRun {
	t.Helper()
	step.Chat = true
	run, err := setUpStep(t, name, step, nil, append(opts, runtime.WithConversations(nil, store))...)
	require.NoError(t, err)
	if message != nil {
		run.exec.(executor.ChatTurnAware).SetChatMessage(*message)
	}
	return run
}

// planStep is an agent.run step of claude.
func planStep() ir.Step {
	return agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Plan the release."})
}

// chatTurnRun is a turn of the agent.run chat step of the fake claude.
func chatTurnRun(t *testing.T, store *memoryConversations, message *ir.ChatMessage) *cliRun {
	t.Helper()
	return chatRun(t, store, "claude", planStep(), message)
}

// placement returns where the CLI name of a turn that runs with env reads
// its conversation.
func placement(t *testing.T, run *cliRun, name string, env map[string]string) agentcli.Placement {
	t.Helper()
	var environ []string
	for key, value := range env {
		environ = append(environ, key+"="+value)
	}
	cli, ok := agentcli.Lookup(name)
	require.True(t, ok)
	dir, err := filepath.EvalSymlinks(strings.TrimSpace(run.file(t, "pwd")))
	require.NoError(t, err)
	placement, err := cli.Conversation.Place(environ, dir)
	require.NoError(t, err)
	return placement
}

// conversationDir returns the folder where claude reads its conversation.
func conversationDir(t *testing.T, run *cliRun, env map[string]string) string {
	t.Helper()
	return placement(t, run, "claude", env).Dir
}

// argsOf returns the arguments of the CLI of run.
func argsOf(t *testing.T, run *cliRun) []string {
	t.Helper()
	return strings.Split(strings.TrimSpace(run.file(t, "args")), "\n")
}

// argAfter returns the argument after flag in args, or "".
func argAfter(args []string, flag string) string {
	if i := slices.Index(args, flag); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

// appendFile appends text to the file path.
func appendFile(t *testing.T, path, text string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.WriteString(text)
	require.NoError(t, errors.Join(err, f.Close()))
}

// keptTurns returns the kept turns of store.
func keptTurns(t *testing.T, store *memoryConversations) []dagrun.ConversationTurn {
	t.Helper()
	turns, err := store.Turns(context.Background())
	require.NoError(t, err)
	return turns
}

const claudeResult = `{"type":"result","subtype":"success","is_error":false,"result":"Ship it."}`

// runFirstTurn runs the first turn of the claude chat step of store, whose
// CLI writes text to the transcript, and returns the session ID.
func runFirstTurn(t *testing.T, store *memoryConversations, text string) string {
	t.Helper()
	first := chatTurnRun(t, store, nil)
	env, done := first.start(t, first.ctx)
	id := argAfter(argsOf(t, first), "--session-id")
	require.NotEmpty(t, id)
	require.NoError(t, os.WriteFile(filepath.Join(conversationDir(t, first, env), id+".jsonl"), []byte(text), 0o600))
	first.finish(t, claudeResult, "0")
	require.NoError(t, <-done)
	return id
}

// A turn of a chat step starts the conversation, a later turn resumes it
// with the files of the earlier turns where the CLI reads them, and the
// store keeps what each turn appended. No file of the conversation stays in
// the CLI's folder after a turn.
func TestAgentChatTurns(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}

	first := chatTurnRun(t, store, nil)
	env, done := first.start(t, first.ctx)
	args := argsOf(t, first)
	assert.NotContains(t, args, "--no-session-persistence")
	id := argAfter(args, "--session-id")
	require.NotEmpty(t, id)
	assert.Equal(t, "Plan the release.", first.file(t, "stdin"))
	transcript := filepath.Join(conversationDir(t, first, env), id+".jsonl")
	require.NoError(t, os.WriteFile(transcript, []byte("turn 1\n"), 0o600))
	first.finish(t, claudeResult, "0")
	require.NoError(t, <-done)
	assert.NoFileExists(t, transcript)

	second := chatTurnRun(t, store, &ir.ChatMessage{Content: "Add the changelog.", By: "alice"})
	env, done = second.start(t, second.ctx)
	args = argsOf(t, second)
	assert.Equal(t, id, argAfter(args, "--resume"))
	assert.Equal(t, "Add the changelog.", second.file(t, "stdin"))
	transcript = filepath.Join(conversationDir(t, second, env), id+".jsonl")
	data, err := os.ReadFile(transcript)
	require.NoError(t, err)
	assert.Equal(t, "turn 1\n", string(data), "the turn reads the files of the earlier turn")
	appendFile(t, transcript, "turn 2\n")
	second.finish(t, claudeResult, "0")
	require.NoError(t, <-done)
	assert.NoFileExists(t, transcript)

	assert.Equal(t, "turn 1\nturn 2\n", store.file(id+".jsonl"))
	turns := keptTurns(t, store)
	require.Len(t, turns, 2)
	assert.Equal(t, dagrun.TurnPromptStep, turns[0].PromptSource)
	assert.Equal(t, "Ship it.", turns[0].Reply)
	assert.Equal(t, dagrun.TurnPromptMessage, turns[1].PromptSource)
	assert.Equal(t, "alice", turns[1].Sender)
	assert.Equal(t, "Add the changelog.", turns[1].Prompt)
}

// A turn whose CLI rewrites a file keeps the file whole, and one whose CLI
// fails on its own is still kept: the conversation holds what it wrote.
func TestAgentChatFailedTurnRewrites(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}
	id := runFirstTurn(t, store, "turn 1\n")

	failed := chatTurnRun(t, store, &ir.ChatMessage{Content: "Compact it."})
	env, done := failed.start(t, failed.ctx)
	require.NoError(t, os.WriteFile(filepath.Join(conversationDir(t, failed, env), id+".jsonl"), []byte("summary\n"), 0o600))
	failed.finish(t, `{"type":"result","subtype":"success","is_error":true,"api_error_status":500,"result":"API Error"}`, "1")
	require.Error(t, <-done)

	assert.Equal(t, "summary\n", store.file(id+".jsonl"))
	turns := keptTurns(t, store)
	require.Len(t, turns, 2)
	assert.False(t, turns[1].Succeeded)
}

// A turn that the step's timeout ends keeps nothing, and the retry runs
// from the head, the files of the turns before it.
func TestAgentChatKilledTurn(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}
	id := runFirstTurn(t, store, "turn 1\n")

	killed := chatTurnRun(t, store, &ir.ChatMessage{Content: "Rewrite it."})
	ctx, cancel := context.WithCancel(killed.ctx)
	env, done := killed.start(t, ctx)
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
	assert.Len(t, keptTurns(t, store), 2)
}

// A push-back of the approval gate runs a turn in the same conversation,
// on the step's prompt and the feedback, which names no stdout log.
func TestAgentChatPushBack(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}
	id := runFirstTurn(t, store, "turn 1\n")

	pushed := chatTurnRun(t, store, nil)
	pushed.exec.(executor.PushBackAware).SetPushBackContext(map[string]string{"FEEDBACK": "cheaper"}, 1)
	pushed.exec.(executor.PushBackPreviousStdoutAware).SetPushBackPreviousStdout("/logs/plan.out")
	_, done := pushed.start(t, pushed.ctx)
	assert.Equal(t, id, argAfter(argsOf(t, pushed), "--resume"))
	prompt := pushed.file(t, "stdin")
	assert.Contains(t, prompt, "Plan the release.")
	assert.Contains(t, prompt, "FEEDBACK: cheaper")
	assert.NotContains(t, prompt, "/logs/plan.out")
	pushed.finish(t, claudeResult, "0")
	require.NoError(t, <-done)
}

// codex chooses the ID of its conversation: the first turn finds it in the
// rollout file that the CLI wrote, and a later turn resumes it from the
// names of the stored files.
func TestAgentChatCodex(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}
	step := agentRunStepOf("codex", ir.AgentRun{Connection: "anthropic-main", Model: "gpt-5", Prompt: "Plan the release."})
	const id = "0199a213-81c0-7800-8aa1-bbab2a035a53"
	rollout := "2026/12/20/rollout-2026-12-20T10-00-00-" + id + ".jsonl"
	answer := `{"type":"turn.started"}
{"type":"item.completed","item":{"id":"item_0","type":"agent_message","text":"Looks good."}}
{"type":"turn.completed","usage":{"input_tokens":1,"output_tokens":1}}`

	first := chatRun(t, store, "codex", step, nil)
	env, done := first.start(t, first.ctx)
	assert.NotContains(t, argsOf(t, first), "--ephemeral")
	path := filepath.Join(placement(t, first, "codex", env).Dir, filepath.FromSlash(rollout))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("turn 1\n"), 0o600))
	first.finish(t, answer, "0")
	require.NoError(t, <-done)
	assert.Equal(t, "turn 1\n", store.file(rollout))
	assert.Equal(t, id, keptTurns(t, store)[0].SessionID)

	second := chatRun(t, store, "codex", step, &ir.ChatMessage{Content: "Go on."})
	env, done = second.start(t, second.ctx)
	args := argsOf(t, second)
	assert.Equal(t, []string{"resume", id, "-"}, args[len(args)-3:])
	path = filepath.Join(placement(t, second, "codex", env).Dir, filepath.FromSlash(rollout))
	appendFile(t, path, "turn 2\n")
	second.finish(t, answer, "0")
	require.NoError(t, <-done)
	assert.Equal(t, "turn 1\nturn 2\n", store.file(rollout))
}

// A harness.run chat step runs its turn with the arguments of the adapter
// after its own, and leaves neither a file of the conversation, the session
// state, nor a folder that it made in the user's config directory of the
// CLI, which outlives the turn. A folder that was there before the turn
// stays. Removing the state follows no link. claude reads the prompt of a
// turn on stdin: the step's prompt and its stdin, or the message alone.
func TestHarnessChatTurn(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}
	configDir, outside := t.TempDir(), t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("mine"), 0o600))
	step := ir.Step{
		Name:           "review",
		Commands:       []ir.CommandEntry{{Command: "Review."}},
		Script:         "the diff",
		ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "claude"}},
	}
	opts := []runtime.ContextOption{runtime.WithEnvVars("CLAUDE_CONFIG_DIR="+configDir, "CLAUDE_CODE_RESUME_FROM_SESSION=other")}

	run := chatRun(t, store, "claude", step, nil, opts...)
	env, done := run.start(t, run.ctx)
	assert.NotContains(t, env, "CLAUDE_CODE_RESUME_FROM_SESSION")
	assert.Equal(t, "Review.\n\nthe diff", run.file(t, "stdin"))
	id := argAfter(argsOf(t, run), "--session-id")
	require.NotEmpty(t, id)
	dir := conversationDir(t, run, env)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, id, "subagents"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, id+".jsonl"), []byte("turn 1\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, id, "subagents", "a.jsonl"), []byte("sub\n"), 0o600))
	for _, state := range []string{"session-env", "file-history"} {
		require.NoError(t, os.MkdirAll(filepath.Join(configDir, state, id), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(configDir, state, id, "x"), nil, 0o600))
	}
	require.NoError(t, os.MkdirAll(filepath.Join(configDir, "tasks"), 0o700))
	require.NoError(t, os.Symlink(outside, filepath.Join(configDir, "tasks", id)))
	require.NoError(t, os.WriteFile(filepath.Join(run.out, "stream"), []byte("Looks good.\n"), 0o600))
	run.exit(t, "0")
	require.NoError(t, <-done)

	assert.Equal(t, "Looks good.\n", run.stdout.String())
	assert.Equal(t, "turn 1\n", store.file(id+".jsonl"))
	assert.Equal(t, "sub\n", store.file(id+"/subagents/a.jsonl"))
	turns := keptTurns(t, store)
	require.Len(t, turns, 1)
	assert.Equal(t, "Looks good.\n", turns[0].Reply)
	assert.Equal(t, id, turns[0].SessionID)
	assert.NoDirExists(t, filepath.Join(configDir, "projects"), "the folders that the turn made go with its files")
	for _, state := range []string{"session-env", "file-history", "tasks"} {
		_, err := os.Lstat(filepath.Join(configDir, state, id))
		assert.ErrorIs(t, err, fs.ErrNotExist, state)
	}
	assert.FileExists(t, filepath.Join(outside, "keep.txt"), "the removal follows no link")

	// A state folder that a link holds is left alone, even when the link
	// stays in the config directory.
	shared := filepath.Join(configDir, "shared", id, "x")
	require.NoError(t, os.MkdirAll(filepath.Dir(shared), 0o700))
	require.NoError(t, os.WriteFile(shared, nil, 0o600))
	require.NoError(t, os.RemoveAll(filepath.Join(configDir, "session-env")))
	require.NoError(t, os.Symlink("shared", filepath.Join(configDir, "session-env")))
	projects := filepath.Join(configDir, "projects")
	require.NoError(t, os.Mkdir(projects, 0o700))

	message := chatRun(t, store, "claude", step, &ir.ChatMessage{Content: "Shorter."}, opts...)
	_, done = message.start(t, message.ctx)
	assert.Equal(t, "Shorter.", message.file(t, "stdin"))
	message.exit(t, "0")
	require.NoError(t, <-done)
	assert.FileExists(t, shared)
	entries, err := os.ReadDir(projects)
	require.NoError(t, err, "a folder from before the turn stays")
	assert.Empty(t, entries)
}

func TestRelativeClaudeConfig(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	t.Parallel()
	store := &memoryConversations{}
	dag := &ir.DAG{Name: "release", WorkingDir: t.TempDir()}
	step := ir.Step{
		Name: "review", Chat: true,
		Commands:       []ir.CommandEntry{{Command: "Review."}},
		ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "claude"}},
	}
	base := config.WithConfig(t.Context(), &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
	run := func(message string) []string {
		out := t.TempDir()
		ctx := runtime.NewContext(base, dag, "run-1", "", runtime.WithConversations(nil, store), runtime.WithEnvVars(
			"PATH="+fakeCLIDirs["claude"]+":/usr/bin:/bin", "OUT="+out,
			"CLAUDE_CONFIG_DIR=conf", "FAKE_CLAUDE_SESSION=1",
		))
		ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))
		exec, err := newHarness(ctx, step)
		require.NoError(t, err)
		if message != "" {
			exec.(executor.ChatTurnAware).SetChatMessage(ir.ChatMessage{Content: message})
		}
		require.NoError(t, exec.Run(ctx))
		return argsOf(t, &cliRun{out: out})
	}
	id := argAfter(run(""), "--session-id")
	require.NotEmpty(t, id)
	assert.Equal(t, id, argAfter(run("Shorter."), "--resume"))
	assert.Equal(t, "Review.\nShorter.\n", store.file(id+".jsonl"))
	assert.NoDirExists(t, filepath.Join(dag.WorkingDir, "conf", "projects"))
}

// liveAttempts reports every attempt as alive or not.
type liveAttempts bool

func (l liveAttempts) AttemptAlive(context.Context, ir.DAGRunRef, ir.DAGRunRef, string) (bool, error) {
	return bool(l), nil
}

// conversationStep is an agent.run step of claude called name that names
// the conversation main.
func conversationStep(name, prompt string) ir.Step {
	step := agentRunStep(ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: prompt})
	step.Name, step.Conversation = name, "main"
	return step
}

// planConversation runs the first turn of the conversation main of store
// in the chat step plan, whose CLI writes "turn 1" to the transcript, and
// returns the session ID.
func planConversation(t *testing.T, store *memoryConversations) string {
	t.Helper()
	first := chatRun(t, store, "claude", conversationStep("plan", "Plan the release."), nil)
	env, done := first.start(t, first.ctx)
	id := argAfter(argsOf(t, first), "--session-id")
	require.NotEmpty(t, id)
	require.NoError(t, os.WriteFile(filepath.Join(conversationDir(t, first, env), id+".jsonl"), []byte("turn 1\n"), 0o600))
	first.finish(t, claudeResult, "0")
	require.NoError(t, <-done)
	return id
}

// implementRun prepares the step implement, which continues the
// conversation main of store with no chat.
func implementRun(t *testing.T, store *memoryConversations, opts ...runtime.ContextOption) *cliRun {
	t.Helper()
	run, err := setUpStep(t, "claude", conversationStep("implement", "Implement the plan."), nil,
		append(opts, runtime.WithConversations(nil, store))...)
	require.NoError(t, err)
	return run
}

// A step that names a conversation, with no chat, continues the turns of
// another step: it resumes the session with the files of the earlier
// turns, keeps its turn, and finishes as an agent step does.
func TestConversationStepTurn(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}
	id := planConversation(t, store)

	run := implementRun(t, store)
	env, done := run.start(t, run.ctx)
	args := argsOf(t, run)
	assert.Equal(t, id, argAfter(args, "--resume"))
	assert.Equal(t, "Implement the plan.", run.file(t, "stdin"))
	transcript := filepath.Join(conversationDir(t, run, env), id+".jsonl")
	data, err := os.ReadFile(transcript)
	require.NoError(t, err)
	assert.Equal(t, "turn 1\n", string(data), "the turn reads the files of the turns of plan")
	appendFile(t, transcript, "turn 2\n")
	run.finish(t, claudeResult, "0")
	require.NoError(t, <-done)

	assert.Equal(t, "turn 1\nturn 2\n", store.file(id+".jsonl"))
	turns := keptTurns(t, store)
	require.Len(t, turns, 2)
	assert.Equal(t, "plan", turns[0].Step)
	assert.Equal(t, "implement", turns[1].Step)
}

// busyRun prepares a step of the conversation main, in which a turn of another
// DAG-run is active.
func busyRun(t *testing.T, alive bool) (*cliRun, *memoryConversations) {
	t.Helper()
	store := &memoryConversations{name: "main", files: map[string][]byte{}, active: &dagrun.ActiveTurn{
		ID: "child-turn", DAGRun: ir.NewDAGRunRef("child", "child-1"), AttemptID: "attempt-1", Step: "review",
	}}
	return implementRun(t, store, runtime.WithAttemptLiveness(liveAttempts(alive))), store
}

// A turn waits, and says so once, while a turn of another DAG-run is active in its
// conversation. It replaces one whose attempt has ended.
func TestConversationStepBusy(t *testing.T) {
	t.Parallel()
	for _, alive := range []bool{true, false} {
		run, store := busyRun(t, alive)
		if alive {
			go func() {
				for store.tried() < 3 {
					time.Sleep(10 * time.Millisecond)
				}
				_ = store.ReleaseTurn(run.ctx, "child-turn")
			}()
		}
		_, done := run.start(t, run.ctx)
		run.finish(t, claudeResult, "0")
		// The CLI wrote no file of the conversation.
		require.ErrorContains(t, <-done, "wrote no file")
		assert.Nil(t, store.active)
		waits := 0
		if alive {
			waits = 1
		}
		assert.Equal(t, waits, strings.Count(run.stderr.String(), `waiting for the conversation "main"`))
	}
}

// The wait for a conversation ends with a stop and with the step's timeout, and
// names the conversation.
func TestConversationWaitEnds(t *testing.T) {
	t.Parallel()
	for want, run := range map[error]func(*cliRun) error{
		context.Canceled: func(run *cliRun) error {
			go func() {
				for !strings.Contains(run.stderr.String(), "waiting for") {
					time.Sleep(10 * time.Millisecond)
				}
				_ = run.exec.Kill(syscall.SIGTERM)
			}()
			return run.exec.Run(run.ctx)
		},
		context.DeadlineExceeded: func(run *cliRun) error {
			ctx, cancel := context.WithTimeout(run.ctx, 100*time.Millisecond)
			defer cancel()
			return run.exec.Run(ctx)
		},
	} {
		step, _ := busyRun(t, true)
		err := run(step)
		require.ErrorIs(t, err, want)
		require.ErrorIs(t, err, dagrun.ErrConversationBusy)
		assert.ErrorContains(t, err, `the conversation "main"`)
	}
}

// A step with ask_user that names a conversation asks within it: its turn
// resumes the session of the earlier step, and the answer to its question
// runs the next turn in the same conversation.
func TestConversationStepAskUser(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}
	id := planConversation(t, store)

	review := conversationStep("review", "Review the plan.")
	first := askUserRun(t, store, review, nil)
	env, done := first.start(t, first.ctx)
	assert.Equal(t, id, argAfter(argsOf(t, first), "--resume"))
	ask(t, first, "Which tests?")
	appendFile(t, filepath.Join(conversationDir(t, first, env), id+".jsonl"), "turn 2\n")
	first.finish(t, claudeConnected+`{"type":"result","subtype":"success","is_error":false,"result":"I asked."}`, "0")
	require.NoError(t, <-done)
	assert.True(t, first.exec.(executor.QuestionAsker).AskedQuestion())

	answer := askUserRun(t, store, review, &ir.ChatMessage{Content: "The unit tests."})
	_, done = answer.start(t, answer.ctx)
	assert.Equal(t, id, argAfter(argsOf(t, answer), "--resume"))
	answer.finish(t, claudeConnected+claudeResult, "0")
	require.NoError(t, <-done)

	turns := keptTurns(t, store)
	require.Len(t, turns, 3)
	assert.Equal(t, []string{"plan", "review", "review"}, []string{turns[0].Step, turns[1].Step, turns[2].Step})
	assert.Equal(t, "Which tests?", turns[1].Reply)
	assert.Equal(t, "The unit tests.", turns[2].Prompt)
}

// A child DAG-run runs a turn in a conversation of its root DAG-run, whatever
// labels the two have.
func TestConversationStepInChildRun(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}

	run := implementRun(t, store, runtime.WithRootDAGRun(ir.NewDAGRunRef("deploy", "root-1")))
	env, done := run.start(t, run.ctx)
	id := argAfter(argsOf(t, run), "--session-id")
	require.NoError(t, os.WriteFile(filepath.Join(conversationDir(t, run, env), id+".jsonl"), []byte("turn 1\n"), 0o600))
	run.finish(t, claudeResult, "0")
	require.NoError(t, <-done)
	require.Len(t, keptTurns(t, store), 1)
}

// A step that names a conversation runs again in the conversation, on its
// prompt with the feedback of a push-back and the output of a failed check.
// The conversation holds its earlier output, which the prompt leaves out.
func TestConversationStepFeedback(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}
	id := planConversation(t, store)

	again := implementRun(t, store)
	pushBack(again, "smaller", "/logs/implement.out")
	failedCheck(t, again, "FAIL\n")
	prompt := promptOf(t, again)
	assert.Equal(t, id, argAfter(argsOf(t, again), "--resume"))
	assert.Contains(t, prompt, "Implement the plan.\n\n")
	assert.Contains(t, prompt, "FEEDBACK: smaller")
	assert.Contains(t, prompt, "Last output:\n```\nFAIL\n```\n")
	assert.NotContains(t, prompt, "Previous")
}

// A message to a step that was pushed back reaches the agent as written.
func TestAgentChatMessageAfterPushBack(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{}
	runFirstTurn(t, store, "turn 1\n")

	answer := chatTurnRun(t, store, &ir.ChatMessage{Content: "Take plan B."})
	pushBack(answer, "cheaper", "/logs/plan.out")
	assert.Equal(t, "Take plan B.", promptOf(t, answer))
}

// A turn is kept when its CLI exited on its own, on this host or in a sandbox,
// with any exit code, and not when a signal or Dagu ended it.
func TestChatTurnExit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		err    error
		killed bool
		want   bool
	}{
		{name: "Success", want: true},
		{name: "Stopped", killed: true},
		{name: "SandboxFailure", err: &guest.ExitError{Code: 1}, want: true},
		{name: "SandboxSignal", err: &guest.ExitError{Code: -1, Signal: "SIGKILL"}},
		{name: "SandboxLost", err: io.ErrUnexpectedEOF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			turn := &chatTurn{}
			turn.exit(tc.err, tc.killed)
			assert.Equal(t, tc.want, turn.exited)
		})
	}
}

// The sandbox finds the conversation and the state of a session where claude
// looks for them, also in the folder of an attempt on a model connection. The
// files are in a folder of this host that the sandbox does not see otherwise.
func TestPlaceInSandbox(t *testing.T) {
	if goruntime.GOOS == "windows" {
		t.Skip("sandboxes do not run on Windows")
	}
	t.Parallel()
	const id = "6f1c2f6e-5b0d-4f0e-9f5c-3a1f5d8c7b21"
	cli, ok := agentcli.Lookup("claude")
	require.True(t, ok)
	ctx := config.WithConfig(context.Background(), &config.Config{Paths: config.PathsConfig{DataDir: t.TempDir()}})
	files := newAttemptFiles(providerConfig{cli: cli})
	t.Cleanup(func() { files.close(io.Discard) })
	home, err := files.Home()
	require.NoError(t, err)

	for _, tc := range []struct{ name, env, config string }{
		{name: "OwnSignIn", env: "HOME=/root", config: "/root/.claude"},
		{name: "Connection", env: "CLAUDE_CONFIG_DIR=" + home, config: home},
		{name: "Relative", env: "CLAUDE_CONFIG_DIR=conf", config: "/repo/conf"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &memoryConversations{name: "main", files: map[string][]byte{id + ".jsonl": []byte("earlier\n")}}
			turn := &chatTurn{cli: cli.Name, conv: store, adapter: cli.Conversation, turn: agentcli.Turn{ID: id}, log: io.Discard}
			known := files.shares()
			shares, err := turn.placeInSandbox(ctx, []string{tc.env}, "/repo", files)
			require.NoError(t, err)

			sources := map[string]string{}
			for _, share := range shares {
				sources[share.Path] = share.Source
				for _, folder := range known {
					assert.False(t, strings.HasPrefix(share.Source, folder.Path), share.Source)
				}
			}
			require.Contains(t, sources, filepath.Join(tc.config, "projects", "-repo"))
			project := sources[filepath.Join(tc.config, "projects", "-repo")]
			data, err := os.ReadFile(filepath.Join(project, id+".jsonl")) //nolint:gosec // a folder of the test
			require.NoError(t, err)
			assert.Equal(t, "earlier\n", string(data))
			assert.Contains(t, sources, filepath.Join(tc.config, "session-env", id))
			require.NoError(t, turn.placed.End(ctx))
		})
	}
}

// A CLI turn does not continue a conversation that an ACP agent keeps, whose
// mark of a prompt it would clear.
func TestAgentChatRefusesACPConversation(t *testing.T) {
	t.Parallel()
	store := &memoryConversations{files: map[string][]byte{}}
	store.session = &dagrun.ConversationSession{Ref: "ref", Prompts: []dagrun.PromptMark{{Step: "plan"}}}

	run := chatTurnRun(t, store, nil)
	err := run.exec.Run(run.ctx)
	require.ErrorContains(t, err, "belongs to an ACP agent")
	assert.Nil(t, store.active)
	assert.Len(t, store.session.Prompts, 1)
}
