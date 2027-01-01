// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/internal/cmn/cmdutil"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/runtime"
	"github.com/dagucloud/dagu/v3/internal/runtime/executor"
)

// acpChatFixture runs turns of one ACP chat step in the run of one store,
// with fresh agent processes and one working directory.
type acpChatFixture struct {
	t     *testing.T
	store *memoryConversations
	dir   string
	// step is the name of the step that runs the turns, "" for "plan".
	step string
	// worker is the worker that runs the turns, "" for the server host.
	worker string
	// plain hides the session of the store, as the store of a worker does.
	plain bool
	// expireOnPrompt ends the turn by its deadline once the agent got the prompt.
	expireOnPrompt bool
	// stopOnPrompt stops the step gracefully once the agent got the prompt.
	stopOnPrompt bool
	// stopOnMark stops the step while the mark of the prompt is stored.
	stopOnMark bool
	// resent tells that a person sends the message of the last turn once more, as
	// a message of its own.
	resent bool
	// pushBack is the push-back iteration of the turns, 0 for none.
	pushBack int
	// personRetries tells that a person asked for the turns as a retry.
	personRetries bool
	// masked holds the values that the turns registered for masking.
	masked []string
	// last is the executor of the last turn.
	last *harnessExecutor
}

// plainConversations is a store without the session of an agent.
type plainConversations struct{ store *memoryConversations }

func (p plainConversations) Open(ctx context.Context, name string) (dagrun.Conversation, error) {
	conv, err := p.store.Open(ctx, name)
	if err != nil {
		return nil, err
	}
	return struct{ dagrun.Conversation }{conv}, nil
}

func newACPChat(t *testing.T) *acpChatFixture {
	t.Helper()
	return &acpChatFixture{t: t, store: &memoryConversations{}, dir: t.TempDir()}
}

// turn runs one turn on the agent of mode with the message, or the step's
// prompt for "", and returns its stdout and error.
func (f *acpChatFixture) turn(mode, message string, chat bool) (string, error) {
	f.t.Helper()
	binary, err := os.Executable()
	require.NoError(f.t, err)
	step := ir.Step{
		Name: cmp.Or(f.step, "plan"), Chat: chat, Conversation: map[bool]string{true: "", false: "main"}[chat],
		ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "agent"}},
		Commands:       []ir.CommandEntry{{Command: "hello"}},
	}
	if mode == "config-fail" {
		step.ExecutorConfig.Config["session_config"] = []any{map[string]any{"model": "big"}}
	}
	dag := &ir.DAG{Name: "acp-chat", WorkingDir: f.dir, MaxCleanUpTime: 300 * time.Millisecond, Harnesses: ir.HarnessDefinitions{"agent": {
		Protocol: "acp", Binary: binary,
		PrefixArgs: []string{"-test.run=^TestACPAgent$", "--", "--acp-test-agent", mode},
	}}}
	var conversations dagrun.RunConversations = f.store
	if f.plain {
		conversations = plainConversations{f.store}
	}
	base := runtime.NewContext(context.Background(), dag, "run-1", "", runtime.WithConversations(nil, conversations), runtime.WithWorkerID(f.worker),
		runtime.WithPersonRetries(f.personRetries))
	ctx := runtime.WithEnv(base, runtime.NewEnv(base, step))
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	exec, err := newHarness(ctx, step)
	require.NoError(f.t, err)
	if message != "" {
		id := "id of " + message
		if f.resent {
			id += ", sent again"
		}
		exec.(executor.ChatTurnAware).SetChatMessage(ir.ChatMessage{ID: id, Content: message})
	}
	if f.pushBack > 0 {
		exec.(executor.PushBackAware).SetPushBackContext(map[string]string{"FEEDBACK": "cheaper"}, f.pushBack)
	}
	var out, stderr bytes.Buffer
	exec.SetStdout(&out)
	exec.SetStderr(&stderr)
	runCtx := context.Context(ctx)
	if f.expireOnPrompt {
		runCtx = expireWhen(ctx, fileAppears(ctx, filepath.Join(f.dir, "prompted")))
	}
	if f.stopOnPrompt {
		go func() {
			<-fileAppears(ctx, filepath.Join(f.dir, "prompted"))
			_ = exec.(*harnessExecutor).Stop(cmdutil.TerminationFromSignal(syscall.SIGTERM))
		}()
	}
	if f.stopOnMark {
		f.store.onMark = func() { _ = exec.(*harnessExecutor).Stop(cmdutil.TerminationFromSignal(syscall.SIGTERM)) }
	}
	f.last = exec.(*harnessExecutor)
	f.last.SetSecretMasker(func(values ...string) { f.masked = append(f.masked, values...) })
	err = exec.Run(runCtx)
	// The runtime masks the registered values in what it shows.
	shown := stderr.String() + errText(err)
	for _, value := range f.masked {
		shown = strings.ReplaceAll(shown, value, "***")
	}
	assert.NotContains(f.t, shown, "test-session", "a session ID is shown")
	return out.String(), err
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func TestACPChatContinues(t *testing.T) {
	f := newACPChat(t)

	out, err := f.turn("echo", "", true)
	require.NoError(t, err)
	assert.Equal(t, "reply:hello", out)
	require.NotNil(t, f.store.session)
	assert.Empty(t, f.store.session.Prompts)
	assert.NoFileExists(t, filepath.Join(f.dir, "loaded"))

	// A fresh agent process loads the session, and its replayed history
	// stays out of the reply.
	out, err = f.turn("echo", "again", true)
	require.NoError(t, err)
	assert.Equal(t, "reply:again", out)
	assert.FileExists(t, filepath.Join(f.dir, "loaded"))

	turns := keptTurns(t, f.store)
	require.Len(t, turns, 2)
	assert.True(t, turns[1].Succeeded)
	assert.Equal(t, "reply:again", turns[1].Reply)
	assert.Empty(t, turns[1].SessionID)
}

func TestACPConversationAcrossSteps(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("echo", "", false)
	require.NoError(t, err)
	f.step = "implement"
	out, err := f.turn("echo", "", false)
	require.NoError(t, err)
	assert.Equal(t, "reply:hello", out)
	assert.FileExists(t, filepath.Join(f.dir, "loaded"))
}

// A turn that failed after its prompt went out is never sent again by
// itself, and a person's message continues the same session.
func TestACPChatUncertainTurn(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("crash-once", "", true)
	require.Error(t, err)
	assert.True(t, f.last.Unsettled())
	require.NotNil(t, f.store.session)
	assert.Len(t, f.store.session.Prompts, 1)
	turns := keptTurns(t, f.store)
	require.Len(t, turns, 1)
	assert.False(t, turns[0].Succeeded)

	// An automatic retry has no message.
	_, err = f.turn("crash-once", "", true)
	require.ErrorContains(t, err, "never sends again by itself")
	assert.True(t, f.last.Unsettled())
	assert.Len(t, keptTurns(t, f.store), 1)
	assert.Nil(t, f.store.active)

	out, err := f.turn("crash-once", "what happened?", true)
	require.NoError(t, err)
	assert.Equal(t, "reply:what happened?", out)
	assert.Empty(t, f.store.session.Prompts)
}

// Only a person sends the prompt of a step that is no chat step again.
func TestACPConversationStepUncertainFails(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("crash-once", "", false)
	require.Error(t, err)
	assert.True(t, f.last.Unsettled())
	_, err = f.turn("crash-once", "", false)
	require.ErrorContains(t, err, "never sends again by itself; retry the step")
	assert.True(t, f.last.Unsettled())

	f.personRetries = true
	out, err := f.turn("crash-once", "", false)
	require.NoError(t, err)
	assert.Equal(t, "reply:hello", out)
	assert.Empty(t, f.store.session.Prompts)
}

// A person who retries the run of a chat still decides by a message.
func TestACPChatPersonRetryWaits(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("crash-once", "", true)
	require.Error(t, err)
	f.personRetries = true
	_, err = f.turn("crash-once", "", true)
	require.ErrorContains(t, err, "never sends again by itself; send a message")
}

// A push-back sends feedback that the agent has not seen, also after a message
// that it may have seen. A retry of the push-back is not sent again.
func TestACPChatPushBackAfterUncertainMessage(t *testing.T) {
	f := newACPChat(t)
	crashed := filepath.Join(f.dir, "crashed")
	require.NoError(t, os.WriteFile(crashed, nil, 0o600))
	_, err := f.turn("crash-once", "", true)
	require.NoError(t, err)
	require.NoError(t, os.Remove(crashed))
	_, err = f.turn("crash-once", "two", true)
	require.Error(t, err)

	f.pushBack = 1
	out, err := f.turn("crash-once", "", true)
	require.NoError(t, err)
	assert.Contains(t, out, "FEEDBACK: cheaper")

	f.pushBack = 2
	require.NoError(t, os.Remove(crashed))
	_, err = f.turn("crash-once", "", true)
	require.Error(t, err)
	_, err = f.turn("crash-once", "", true)
	require.ErrorContains(t, err, "never sends again by itself")
}

// A chat that starts over, as after a retry of an earlier step, sends the prompt
// of its step. The mark of a message stands for another prompt.
func TestACPChatStartsOverAfterUncertainMessage(t *testing.T) {
	f := newACPChat(t)
	crashed := filepath.Join(f.dir, "crashed")
	require.NoError(t, os.WriteFile(crashed, nil, 0o600))
	_, err := f.turn("crash-once", "", true)
	require.NoError(t, err)
	require.NoError(t, os.Remove(crashed))
	_, err = f.turn("crash-once", "two", true)
	require.Error(t, err)

	out, err := f.turn("crash-once", "", true)
	require.NoError(t, err)
	assert.Equal(t, "reply:hello", out)
	assert.Empty(t, f.store.session.Prompts)
}

// The mark of an unfinished prompt stops only the step that sent it. A later
// step of the conversation sends a prompt that the agent has not seen, and does
// not settle the mark, so a retry of the first step is still refused.
func TestACPConversationLaterStepAfterUncertainTurn(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("crash-once", "", false)
	require.Error(t, err)
	assert.Len(t, f.store.session.Prompts, 1)

	f.step = "implement"
	out, err := f.turn("crash-once", "", false)
	require.NoError(t, err)
	assert.Equal(t, "reply:hello", out)

	f.step = ""
	_, err = f.turn("crash-once", "", false)
	require.ErrorContains(t, err, "never sends again by itself")
	f.personRetries = true
	_, err = f.turn("crash-once", "", false)
	require.NoError(t, err)
	assert.Empty(t, f.store.session.Prompts)
}

// A turn that fails before its prompt leaves nothing marked.
func TestACPChatNoLoadSession(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("noload", "", true)
	require.ErrorContains(t, err, "loadSession")
	assert.False(t, f.last.Unsettled())
	assert.Nil(t, f.store.session)
	assert.Nil(t, f.store.active)
	assert.Empty(t, keptTurns(t, f.store))
}

func TestACPChatChangedBinding(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("echo", "", true)
	require.NoError(t, err)
	_, err = f.turn("echo+close", "next", true)
	require.ErrorContains(t, err, "same agent endpoint or command")
	f.dir = t.TempDir()
	_, err = f.turn("echo", "next", true)
	require.ErrorContains(t, err, "same working directory")
	assert.NotContains(t, errText(err), f.dir)
	assert.Nil(t, f.store.active)
}

func TestACPChatLostSession(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("echo", "", true)
	require.NoError(t, err)
	f.store.session.Ref = "missing"
	_, err = f.turn("echo", "next", true)
	require.ErrorContains(t, err, "never replaces it")
	require.ErrorContains(t, err, "unknown session ***")
	assert.NotContains(t, errText(err), "missing")
	assert.Equal(t, "missing", f.store.session.Ref)
}

var _ dagrun.SessionConversation = (*memoryConversations)(nil)

// A step that exceeds its time limit lets the agent end its turn after
// session/cancel before the agent is killed.
func TestACPTimeoutGrace(t *testing.T) {
	t.Parallel()
	step, dag := acpSessionStep("wait", "")
	ctx := newHarnessTestContext(t, dag, step)
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	exec.SetStderr(&bytes.Buffer{})
	dir := exec.(*harnessExecutor).workDir
	err = exec.Run(expireWhen(ctx, fileAppears(ctx, filepath.Join(dir, "prompted"))))
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.FileExists(t, filepath.Join(dir, "cancelled"))
}

// A conversation with an ACP agent is refused where the session cannot be
// kept: on a worker, and in a store that holds no session.
func TestACPChatRefusedPlaces(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode string
		set  func(*acpChatFixture)
		want string
	}{
		// The agent of the mode version fails as soon as it is asked, so the
		// refusal shows that it never was.
		{"worker", "version", func(f *acpChatFixture) { f.worker = "worker-1" }, "server host only"},
		{"store", "echo", func(f *acpChatFixture) { f.plain = true }, "keeps no session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newACPChat(t)
			tc.set(f)
			_, err := f.turn(tc.mode, "", true)
			require.ErrorContains(t, err, tc.want)
			assert.Nil(t, f.store.session)
			assert.Nil(t, f.store.active)
			assert.Empty(t, keptTurns(t, f.store))
		})
	}
}

// A turn that hit its deadline after the prompt went out leaves the mark, so
// no retry sends the prompt again; a person's message continues it.
func TestACPChatDeadlineLeavesMark(t *testing.T) {
	f := newACPChat(t)
	f.expireOnPrompt = true

	_, err := f.turn("wait", "", true)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotNil(t, f.store.session)
	assert.Len(t, f.store.session.Prompts, 1)
	turns := keptTurns(t, f.store)
	require.Len(t, turns, 1)
	assert.False(t, turns[0].Succeeded)

	f.expireOnPrompt = false
	_, err = f.turn("wait", "", true)
	require.ErrorContains(t, err, "never sends again by itself")
	assert.Len(t, keptTurns(t, f.store), 1)
}

// A turn that a stop cancelled after the prompt went out leaves the mark too.
func TestACPChatStopLeavesMark(t *testing.T) {
	// The agent of the mode wait-endturn answers the stop with end_turn.
	for _, mode := range []string{"wait", "wait-endturn"} {
		t.Run(mode, func(t *testing.T) {
			f := newACPChat(t)
			f.stopOnPrompt = true

			_, err := f.turn(mode, "", true)
			require.ErrorIs(t, err, context.Canceled)
			require.NotNil(t, f.store.session)
			assert.Len(t, f.store.session.Prompts, 1)

			f.stopOnPrompt = false
			_, err = f.turn(mode, "", true)
			require.ErrorContains(t, err, "never sends again by itself")
		})
	}
}

// A stop that arrives while the mark is stored keeps the prompt from the agent.
func TestACPChatStopWhileMarking(t *testing.T) {
	f := newACPChat(t)
	f.stopOnMark = true

	_, err := f.turn("wait", "", true)
	require.ErrorIs(t, err, context.Canceled)
	assert.NoFileExists(t, filepath.Join(f.dir, "prompted"))
}

// A message turn that crashed after its mark is not sent again when the
// same message is delivered again, as a retry or a resume does; a new
// message continues, also one with the same content.
func TestACPChatSameMessageNotReplayed(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("crash-once", "", true)
	require.Error(t, err)
	require.NoError(t, os.Remove(filepath.Join(f.dir, "crashed")))
	_, err = f.turn("crash-once", "do it", true)
	require.Error(t, err)
	assert.Len(t, f.store.session.Prompts, 1)

	_, err = f.turn("crash-once", "do it", true)
	require.ErrorContains(t, err, "never sends again by itself")
	assert.Len(t, keptTurns(t, f.store), 2)
	assert.Len(t, f.store.session.Prompts, 1)

	f.resent = true
	out, err := f.turn("crash-once", "do it", true)
	require.NoError(t, err)
	assert.Equal(t, "reply:do it", out)
}

// Whether a prompt can go out again does not depend on the agent: the mark
// refuses it before the agent starts, also when the agent is gone or changed.
func TestACPChatMarkBeforeAgent(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("crash-once", "", true)
	require.Error(t, err)

	// The agent of the mode version fails as soon as it is asked.
	_, err = f.turn("version", "", true)
	require.ErrorContains(t, err, "never sends again by itself")
	assert.True(t, f.last.Unsettled())
	assert.Nil(t, f.store.active)
}

// A mark that another attempt of the step stores after the first check refuses
// the prompt too, once the turn has started.
func TestACPChatMarkBeforeTurn(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("echo", "", false)
	require.NoError(t, err)
	f.store.onStart = func() {
		f.store.session = new(f.store.session.WithPrompt(dagrun.PromptMark{DAGRun: ir.NewDAGRunRef("acp-chat", "run-1"), Step: "plan"}))
	}
	_, err = f.turn("echo", "", false)
	require.ErrorContains(t, err, "never sends again by itself")
	assert.True(t, f.last.Unsettled())
	assert.Nil(t, f.store.active)
	assert.Len(t, keptTurns(t, f.store), 1)
}

// An agent that names the session of the conversation while it starts does not
// show it.
func TestACPChatSessionMaskedAtStart(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("echo", "", true)
	require.NoError(t, err)
	f.masked = nil
	_, err = f.turn("resume-fail", "next", true)
	require.ErrorContains(t, err, "cannot resume")
}

// An agent that advertises session/close is asked to close the session after
// each turn, and the next turn, in a new process, still loads it.
func TestACPChatCloseThenLoad(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("echo+close", "", true)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(f.dir, "closed"))
	require.NoError(t, os.Remove(filepath.Join(f.dir, "closed")))

	out, err := f.turn("echo+close", "again", true)
	require.NoError(t, err)
	assert.Equal(t, "reply:again", out)
	assert.FileExists(t, filepath.Join(f.dir, "loaded"))
	assert.FileExists(t, filepath.Join(f.dir, "closed"))
}

// A graceful stop of a step that is no conversation still closes the
// session once the agent ended its turn, as it did before conversations.
func TestACPStopClosesSession(t *testing.T) {
	t.Parallel()
	step, dag := acpSessionStep("wait+close", "")
	ctx := newHarnessTestContext(t, dag, step)
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	exec, err := newHarness(ctx, step)
	require.NoError(t, err)
	exec.SetStderr(&bytes.Buffer{})
	e := exec.(*harnessExecutor)
	go func() {
		<-fileAppears(ctx, filepath.Join(e.workDir, "prompted"))
		_ = e.Stop(cmdutil.TerminationFromSignal(syscall.SIGTERM))
	}()
	require.ErrorIs(t, e.Run(ctx), context.Canceled)
	assert.FileExists(t, filepath.Join(e.workDir, "closed"))
}

// The binding holds a hash of the command or endpoint, since its arguments
// can hold a credential, and a malformed endpoint still binds.
func TestACPBindingTarget(t *testing.T) {
	f := newACPChat(t)
	_, err := f.turn("echo", "", true)
	require.NoError(t, err)
	target := f.store.session.Binding.Target
	assert.NotContains(t, target, "acp-test-agent")
	assert.Len(t, target, 64)

	assert.Equal(t, acpEndpointTarget("wss://a.example/x?token=1"), acpEndpointTarget("wss://u:p@a.example/x?token=2"))
	assert.NotEqual(t, acpEndpointTarget("wss://a.example/x"), acpEndpointTarget("wss://b.example/x"))
	assert.NotEqual(t, acpEndpointTarget("://bad one"), acpEndpointTarget("://bad two"))
}

// A later turn that the agent cannot continue, as one that no longer loads
// sessions, leaves no mark.
func TestACPChatLaterNoLoad(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("echo", "", true)
	require.NoError(t, err)
	_, err = f.turn("noload", "next", true)
	require.ErrorContains(t, err, "loadSession")
	assert.False(t, f.last.Unsettled())
	assert.Nil(t, f.store.active)
	assert.Empty(t, f.store.session.Prompts)
}

// The session reference never reaches the stored turn, also when a message
// repeats it.
func TestACPChatMasksSession(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("echo", "", true)
	require.NoError(t, err)
	_, err = f.turn("echo", "is it test-session?", true)
	require.NoError(t, err)
	for _, turn := range keptTurns(t, f.store) {
		assert.NotContains(t, turn.Prompt+turn.Reply, "test-session")
	}
}

// A turn whose agent ignores session/cancel past the cleanup time keeps the
// mark and fails with the deadline.
func TestACPChatTimeoutIgnoredCancel(t *testing.T) {
	f := newACPChat(t)
	f.expireOnPrompt = true

	_, err := f.turn("wait-ignore", "", true)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Equal(t, 124, f.last.ExitCode())
	assert.True(t, f.last.Unsettled())
	assert.Len(t, f.store.session.Prompts, 1)
}

// An agent that ends its turn with end_turn while the step cleans up after
// its deadline did not finish in time: the turn fails and keeps the mark.
func TestACPChatTimeoutEndTurn(t *testing.T) {
	f := newACPChat(t)
	f.expireOnPrompt = true

	_, err := f.turn("wait-endturn", "", true)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Len(t, f.store.session.Prompts, 1)
	turns := keptTurns(t, f.store)
	require.Len(t, turns, 1)
	assert.False(t, turns[0].Succeeded)
}

// The reply of a turn is bounded by the bytes appended, whatever the chunks.
func TestACPReplyLimit(t *testing.T) {
	t.Parallel()
	for _, size := range []int{acpReplyLimit/3 + 1, 900 << 10} {
		client := &acpHarnessClient{}
		for range 4 {
			client.keepReply(strings.Repeat("x", size))
		}
		assert.Equal(t, acpReplyLimit, client.reply.Len(), size)
	}
	client := &acpHarnessClient{}
	client.keepReply(strings.Repeat("a", acpReplyLimit-1))
	client.keepReply("é")
	assert.Equal(t, acpReplyLimit-1, client.reply.Len(), "a character is not cut")
}

// An ACP turn and a CLI turn never share a conversation.
func TestACPChatRefusesCLIConversation(t *testing.T) {
	f := newACPChat(t)
	f.store.files = map[string][]byte{"session.jsonl": []byte("cli")}
	f.store.name = "step/run-1/plan"
	_, err := f.turn("echo", "", true)
	require.ErrorContains(t, err, "belongs to a CLI")
	assert.Nil(t, f.store.active)
}

// An agent that the prompt never reached leaves the turn settled, also after
// earlier turns.
func TestACPChatUnreachedAgent(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("version", "", true)
	require.ErrorContains(t, err, "unsupported protocol version")
	assert.False(t, f.last.Unsettled())

	_, err = f.turn("echo", "", true)
	require.NoError(t, err)
	_, err = f.turn("version", "next", true)
	require.ErrorContains(t, err, "unsupported protocol version")
	assert.False(t, f.last.Unsettled())
	assert.Nil(t, f.store.active)
}

// The agent has seen the prompt of a kept turn, so what fails the step after
// it, as the capture of its outputs, is unsettled too.
func TestACPChatKeptTurnIsUnsettled(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("echo", "", true)
	require.NoError(t, err)
	assert.True(t, f.last.Unsettled())
}

// The session reference is masked in the error of a failed session_config,
// which the agent can word with it.
func TestACPChatMasksSessionOnConfigFailure(t *testing.T) {
	f := newACPChat(t)

	_, err := f.turn("config-fail", "", true)
	require.ErrorContains(t, err, "cannot configure")
	assert.Contains(t, f.masked, "test-session")
}

// A kept turn whose runner completion has not yet been acknowledged is
// recovered from the store without starting an agent or resending the prompt,
// while receipts remain scoped to their DAG-run, step, message, and push-back.
func TestACPChatCompletionReceiptRecovery(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := &memoryConversations{}
	dir := t.TempDir()
	dag := &ir.DAG{
		Name:       "acp-chat",
		WorkingDir: dir,
		Harnesses: ir.HarnessDefinitions{
			"agent": {Protocol: "acp", Binary: filepath.Join(dir, "missing-agent")},
		},
	}
	dagRun := ir.NewDAGRunRef(dag.Name, "run-1")
	conv, err := store.Open(ctx, "main")
	require.NoError(t, err)
	sessConv := conv.(dagrun.SessionConversation)

	// Legacy head JSON without receipts loads cleanly.
	var legacy dagrun.ConversationSession
	require.NoError(t, json.Unmarshal([]byte(`{"ref":"legacy-ref","binding":{}}`), &legacy))
	assert.Nil(t, legacy.Receipt(dagRun, "plan"))

	// Seed a durably kept turn for ("plan", "msg-1", pushBack=2) whose runner
	// node completion has not been acknowledged.
	binding := acpBinding(providerConfig{
		name:       "agent",
		definition: dag.Harnesses["agent"],
	})
	binding.WorkDir = dir
	head, err := sessConv.StartTurn(ctx, dagrun.StartTurnRequest{DAGRun: dagRun, Step: "plan"})
	require.NoError(t, err)
	turnID := head.Active.ID
	require.NoError(t, sessConv.MarkPrompted(ctx, turnID, "test-session", binding, dagrun.PromptMark{
		MessageID: "id of msg-1",
		PushBack:  2,
	}))
	kept, err := sessConv.KeepTurn(ctx, dagrun.KeepTurnRequest{
		TurnID: turnID,
		Turn: dagrun.ConversationTurn{
			Prompt:    "msg-1",
			Reply:     "reply:kept-answer",
			Succeeded: true,
		},
	})
	require.NoError(t, err)
	require.NotNil(t, kept.Session)
	require.NotNil(t, kept.Session.Receipt(dagRun, "plan"))

	newExec := func(runID, stepName, msg string, pushBack int) *harnessExecutor {
		step := ir.Step{
			Name:           stepName,
			Chat:           true,
			Conversation:   "main",
			ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "agent"}},
			Commands:       []ir.CommandEntry{{Command: "hello"}},
		}
		base := runtime.NewContext(ctx, dag, runID, "", runtime.WithConversations(nil, store))
		stepCtx := runtime.WithEnv(base, runtime.NewEnv(base, step))
		exec, execErr := newHarness(stepCtx, step)
		require.NoError(t, execErr)
		h := exec.(*harnessExecutor)
		if msg != "" {
			h.SetChatMessage(ir.ChatMessage{ID: "id of " + msg, Content: msg})
		}
		if pushBack > 0 {
			h.SetPushBackContext(map[string]string{"FEEDBACK": "x"}, pushBack)
		}
		return h
	}

	// Different step, message, push-back iteration, or DAG-run must not match.
	for _, tc := range []struct {
		name     string
		runID    string
		step     string
		msg      string
		pushBack int
	}{
		{"other step", "run-1", "implement", "msg-1", 2},
		{"other message", "run-1", "plan", "msg-2", 2},
		{"other push-back", "run-1", "plan", "msg-1", 3},
		{"other dag-run", "run-2", "plan", "msg-1", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newExec(tc.runID, tc.step, tc.msg, tc.pushBack)
			base := runtime.NewContext(ctx, dag, tc.runID, "", runtime.WithConversations(nil, store))
			stepCtx := runtime.WithEnv(base, runtime.NewEnv(base, h.step))
			_, recovered, recErr := h.recoverACPChat(stepCtx)
			require.NoError(t, recErr)
			assert.False(t, recovered)
		})
	}

	// Matching attempt recovers the kept reply via Run without invoking the
	// missing agent binary, then SettleTurnReceipt clears the receipt.
	base := runtime.NewContext(ctx, dag, "run-1", "", runtime.WithConversations(nil, store))
	h := newExec("run-1", "plan", "msg-1", 2)
	stepCtx := runtime.WithEnv(base, runtime.NewEnv(base, h.step))
	var out, errBuf bytes.Buffer
	h.SetStdout(&out)
	h.SetStderr(&errBuf)
	triesBefore := store.tried()
	require.NoError(t, h.Run(stepCtx))
	assert.Equal(t, triesBefore, store.tried(), "recovery must not start a new turn")
	assert.Equal(t, 0, h.ExitCode())
	assert.True(t, h.Unsettled())
	assert.Equal(t, "reply:kept-answer", out.String())

	// Wrong-step settlement cannot clear plan's receipt; matching settlement does.
	require.NoError(t, sessConv.AckTurnReceipt(ctx, dagRun, "implement", turnID))
	after, err := sessConv.Head(ctx)
	require.NoError(t, err)
	assert.NotNil(t, after.Session.Receipt(dagRun, "plan"))

	require.NoError(t, h.SettleTurnReceipt(ctx))
	after, err = sessConv.Head(ctx)
	require.NoError(t, err)
	assert.Nil(t, after.Session.Receipt(dagRun, "plan"))
}

// A lost KeepTurn response still recognizes completion via the step's receipt
// even when another step in the same conversation has moved LastTurnID.
func TestACPChatLostKeepResponseWithMovedLastTurnID(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	store := &memoryConversations{keepErr: errors.New("network timeout")}
	dir := t.TempDir()
	dag := &ir.DAG{Name: "acp-chat", WorkingDir: dir}
	dagRun := ir.NewDAGRunRef(dag.Name, "run-1")
	conv, err := store.Open(ctx, "main")
	require.NoError(t, err)
	sessConv := conv.(dagrun.SessionConversation)

	head, err := sessConv.StartTurn(ctx, dagrun.StartTurnRequest{DAGRun: dagRun, Step: "plan"})
	require.NoError(t, err)
	planTurnID := head.Active.ID
	require.NoError(t, sessConv.MarkPrompted(ctx, planTurnID, "test-session", dagrun.SessionBinding{}, dagrun.PromptMark{}))

	h := &harnessExecutor{
		step: ir.Step{Name: "plan", ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "agent"}}},
	}
	chat := &acpChat{
		turn:     &chatTurn{conv: sessConv, activeID: planTurnID, record: dagrun.ConversationTurn{DAGRun: dagRun, Step: "plan", Prompt: "hello"}},
		conv:     sessConv,
		prompted: true,
		ref:      "test-session",
	}
	require.NoError(t, chat.end(ctx, h, "reply:hello", false, nil))
	require.NotNil(t, h.keptTurn)
	assert.Equal(t, planTurnID, h.keptTurn.turnID)

	// Another step advancing LastTurnID still matches plan's receipt via hasKeptTurn.
	otherHead := dagrun.ConversationHead{
		LastTurnID: "other-turn",
		Session: &dagrun.ConversationSession{
			Ref: "test-session",
			Receipts: []dagrun.TurnReceipt{{
				DAGRun: dagRun,
				Step:   "plan",
				TurnID: planTurnID,
			}},
		},
	}
	assert.True(t, hasKeptTurn(otherHead, dagRun, "plan", planTurnID))
}

func TestACPChatRecoveryRejectsTruncatedAndRestoresStepOutputs(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	t.Run("rejects truncated reply", func(t *testing.T) {
		store := &memoryConversations{}
		dir := t.TempDir()
		dag := &ir.DAG{
			Name:       "acp-trunc",
			WorkingDir: dir,
			Harnesses: ir.HarnessDefinitions{
				"agent": {Protocol: "acp", Binary: filepath.Join(dir, "missing-agent")},
			},
		}
		dagRun := ir.NewDAGRunRef(dag.Name, "run-1")
		conv, err := store.Open(ctx, "main")
		require.NoError(t, err)
		sessConv := conv.(dagrun.SessionConversation)

		binding := acpBinding(providerConfig{name: "agent", definition: dag.Harnesses["agent"]})
		binding.WorkDir = dir
		head, err := sessConv.StartTurn(ctx, dagrun.StartTurnRequest{DAGRun: dagRun, Step: "plan"})
		require.NoError(t, err)
		turnID := head.Active.ID
		require.NoError(t, sessConv.MarkPrompted(ctx, turnID, "sess-1", binding, dagrun.PromptMark{}))

		c := &acpHarnessClient{}
		c.keepReply(strings.Repeat("a", acpReplyLimit+10))
		reply, truncated := c.replyOutcome()
		require.True(t, truncated)

		_, err = sessConv.KeepTurn(ctx, dagrun.KeepTurnRequest{
			TurnID: turnID,
			Turn: dagrun.ConversationTurn{
				Reply:          reply,
				Succeeded:      true,
				ReplyTruncated: truncated,
			},
		})
		require.NoError(t, err)

		step := ir.Step{Name: "plan", Chat: true, Conversation: "main", ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "agent"}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
		base := runtime.NewContext(ctx, dag, "run-1", "", runtime.WithConversations(nil, store))
		stepCtx := runtime.WithEnv(base, runtime.NewEnv(base, step))
		exec, err := newHarness(stepCtx, step)
		require.NoError(t, err)
		h := exec.(*harnessExecutor)
		_, recovered, recErr := h.recoverACPChat(stepCtx)
		assert.False(t, recovered)
		require.ErrorContains(t, recErr, "truncated")
	})

	t.Run("saves and restores named step outputs", func(t *testing.T) {
		store := &memoryConversations{}
		dir := t.TempDir()
		dag := &ir.DAG{
			Name:       "acp-outputs",
			WorkingDir: dir,
			Harnesses: ir.HarnessDefinitions{
				"agent": {Protocol: "acp", Binary: filepath.Join(dir, "missing-agent")},
			},
		}
		dagRun := ir.NewDAGRunRef(dag.Name, "run-1")
		conv, err := store.Open(ctx, "main")
		require.NoError(t, err)
		sessConv := conv.(dagrun.SessionConversation)

		binding := acpBinding(providerConfig{name: "agent", definition: dag.Harnesses["agent"]})
		binding.WorkDir = dir
		head, err := sessConv.StartTurn(ctx, dagrun.StartTurnRequest{DAGRun: dagRun, Step: "plan"})
		require.NoError(t, err)
		turnID := head.Active.ID
		require.NoError(t, sessConv.MarkPrompted(ctx, turnID, "sess-1", binding, dagrun.PromptMark{}))

		origOut := filepath.Join(dir, "attempt0.output")
		require.NoError(t, os.WriteFile(origOut, []byte("RESULT=done\n"), 0o600))
		step := ir.Step{Name: "plan", Chat: true, Conversation: "main", ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "agent"}}, Commands: []ir.CommandEntry{{Command: "hello"}}}
		base := runtime.NewContext(ctx, dag, "run-1", "", runtime.WithConversations(nil, store))
		env0 := runtime.NewEnv(base, step)
		env0.OutputFile = origOut
		ctx0 := runtime.WithEnv(base, env0)

		h0 := &harnessExecutor{step: step}
		chat := &acpChat{
			turn:     &chatTurn{conv: sessConv, activeID: turnID, record: dagrun.ConversationTurn{DAGRun: dagRun, Step: "plan", Prompt: "go"}},
			conv:     sessConv,
			prompted: true,
			ref:      "sess-1",
		}
		require.NoError(t, chat.end(ctx0, h0, "reply:ok", false, nil))

		recOut := filepath.Join(dir, "attempt1.output")
		env1 := runtime.NewEnv(base, step)
		env1.OutputFile = recOut
		ctx1 := runtime.WithEnv(base, env1)
		exec, err := newHarness(ctx1, step)
		require.NoError(t, err)
		h1 := exec.(*harnessExecutor)
		spool, recovered, recErr := h1.recoverACPChat(ctx1)
		require.NoError(t, recErr)
		require.True(t, recovered)
		require.NotNil(t, spool)
		_ = spool.Close()

		data, err := os.ReadFile(recOut)
		require.NoError(t, err)
		assert.Equal(t, "RESULT=done\n", string(data))
	})
}
