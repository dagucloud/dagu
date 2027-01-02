// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"bytes"
	"cmp"
	"context"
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
	// prompt is the prompt of the step, "" for "hello".
	prompt string
	// namesOutput tells that the prompt also names the output file of the step.
	namesOutput bool
	// runID is the ID of the run, "" for "run-1".
	runID string
	// dies ends the run after the turn, before its status holds the end of the
	// step.
	dies bool
	// outputs is what the agent leaves in the output file of the step.
	outputs string
	// secret is the value of a secret of the run, "" for none.
	secret string
	// published is the output file of the last turn.
	published string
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
	outputFile := filepath.Join(f.t.TempDir(), "output")
	prompt := cmp.Or(f.prompt, "hello")
	if f.namesOutput {
		prompt += " " + outputFile
	}
	step := ir.Step{
		Name: cmp.Or(f.step, "plan"), Chat: chat, Conversation: map[bool]string{true: "", false: "main"}[chat],
		ExecutorConfig: ir.ExecutorConfig{Config: map[string]any{"provider": "agent"}},
		Commands:       []ir.CommandEntry{{Command: prompt}},
		Outputs:        []ir.StepOutputDeclaration{{Name: "session_id"}},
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
	opts := []runtime.ContextOption{runtime.WithConversations(nil, conversations), runtime.WithWorkerID(f.worker), runtime.WithPersonRetries(f.personRetries)}
	if f.secret != "" {
		opts = append(opts, runtime.WithSecrets([]string{"TOKEN=" + f.secret}))
	}
	base := runtime.NewContext(context.Background(), dag, cmp.Or(f.runID, "run-1"), "", opts...)
	env := runtime.NewEnv(base, step)
	env.OutputFile = outputFile
	require.NoError(f.t, os.WriteFile(env.OutputFile, []byte(f.outputs), 0o600))
	ctx := runtime.WithEnv(base, env)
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
	if !f.dies {
		require.NoError(f.t, f.last.SettleTurnReceipt(ctx))
	}
	published, readErr := os.ReadFile(env.OutputFile)
	require.NoError(f.t, readErr)
	f.published = string(published)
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
	_, whole := client.answer()
	assert.True(t, whole)
	client.keepReply("é")
	reply, whole := client.answer()
	assert.Len(t, reply, acpReplyLimit-1, "a character is not cut")
	assert.False(t, whole, "a cut reply is not the answer")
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

// answerAndDie runs a turn that the agent answers, in a run that dies before its
// status holds the end of the step.
func (f *acpChatFixture) answerAndDie(chat bool) {
	f.t.Helper()
	f.dies = true
	out, err := f.turn("echo", "", chat)
	require.NoError(f.t, err)
	require.Equal(f.t, "reply:hello", out)
	require.Len(f.t, f.store.session.Receipts, 1)
	f.dies, f.outputs = false, ""
}

// A step whose run died after the agent answered ends with that answer, and the
// agent does not run again. Once the step ended, its prompt goes out again.
func TestACPChatRestoresAnswer(t *testing.T) {
	for _, tc := range []struct {
		name                string
		chat, personRetries bool
	}{
		{name: "Chat", chat: true},
		{name: "ChatPersonRetry", chat: true, personRetries: true},
		{name: "Step"},
		{name: "StepPersonRetry", personRetries: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newACPChat(t)
			f.outputs = "RESULT=done\n"
			f.answerAndDie(tc.chat)
			f.personRetries = tc.personRetries

			out, err := f.turn("crash", "", tc.chat)
			require.NoError(t, err)
			assert.Equal(t, "reply:hello", out)
			assert.Equal(t, "RESULT=done\nsession_id=test-session\n", f.published)
			assert.Equal(t, 1, f.store.tried(), "the restored turn is no new turn")
			assert.Zero(t, f.last.ExitCode())
			assert.True(t, f.last.Unsettled())
			assert.Empty(t, f.store.session.Receipts)

			_, err = f.turn("echo", "", tc.chat)
			require.NoError(t, err)
			assert.Equal(t, 2, f.store.tried())
		})
	}
}

// The answer stands for its own prompt only.
func TestACPChatSendsOtherPromptAfterAnswer(t *testing.T) {
	for _, tc := range []struct {
		name    string
		message string
		change  func(*acpChatFixture)
		want    string
	}{
		{name: "Step", change: func(f *acpChatFixture) { f.step = "implement" }, want: "reply:hello"},
		{name: "Run", change: func(f *acpChatFixture) { f.runID = "run-2" }, want: "reply:hello"},
		{name: "Message", message: "next", change: func(*acpChatFixture) {}, want: "reply:next"},
		{name: "PushBack", change: func(f *acpChatFixture) { f.pushBack = 1 }, want: "FEEDBACK: cheaper"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newACPChat(t)
			chat := tc.message != ""
			f.answerAndDie(chat)

			tc.change(f)
			out, err := f.turn("echo", tc.message, chat)
			require.NoError(t, err)
			assert.Contains(t, out, tc.want)
			assert.Equal(t, 2, f.store.tried())
		})
	}
}

// The prompt of a step can change before a retry, as when an earlier step has run
// again. The kept answer is then none to the new prompt, which only a person sends.
func TestACPChatChangedPromptAfterAnswer(t *testing.T) {
	f := newACPChat(t)
	f.answerAndDie(false)
	f.prompt = "changed"

	out, err := f.turn("echo", "", false)
	require.ErrorContains(t, err, "already answered")
	assert.Empty(t, out)
	assert.Equal(t, 1, f.store.tried())

	f.personRetries = true
	out, err = f.turn("echo", "", false)
	require.NoError(t, err)
	assert.Equal(t, "reply:changed", out)
}

// The output file of a step has another path in each attempt, which does not
// make the prompt that names it another one.
func TestACPChatRestoresAnswerToOutputFilePrompt(t *testing.T) {
	f := newACPChat(t)
	f.namesOutput, f.dies = true, true
	answer, err := f.turn("echo", "", false)
	require.NoError(t, err)
	f.dies = false

	out, err := f.turn("crash", "", false)
	require.NoError(t, err)
	assert.Equal(t, answer, out)
	assert.Equal(t, 1, f.store.tried())
}

// An answer that the store cannot hold unchanged is never restored in part. Only
// a person decides what follows, and no secret is stored.
func TestACPChatAnswerNotRestorable(t *testing.T) {
	const secret = "s3cr3t-value"
	for _, tc := range []struct {
		name, outputs, secret string
	}{
		{name: "SecretInOutputs", outputs: "URL=https://x/" + secret + "\n", secret: secret},
		{name: "SecretInReply", outputs: "RESULT=done\n", secret: "reply:hello"},
		{name: "LargeOutputs", outputs: strings.Repeat("x", receiptOutputsLimit+1)},
		{name: "BinaryOutputs", outputs: "RESULT=\xff\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newACPChat(t)
			f.outputs, f.secret = tc.outputs, tc.secret
			f.answerAndDie(false)
			assert.Empty(t, f.store.session.Receipts[0].Outputs)

			out, err := f.turn("echo", "", false)
			require.ErrorContains(t, err, "already answered")
			require.ErrorContains(t, err, "retry the step to send it again")
			assert.Empty(t, out)
			assert.Empty(t, f.published)
			assert.True(t, f.last.Unsettled())
			assert.Equal(t, 1, f.store.tried())

			f.personRetries = true
			_, err = f.turn("echo", "", false)
			require.NoError(t, err)
			assert.Equal(t, 2, f.store.tried())
			assert.Empty(t, f.store.session.Receipts)
		})
	}

	t.Run("Chat", func(t *testing.T) {
		f := newACPChat(t)
		f.outputs = "RESULT=\xff\n"
		f.answerAndDie(true)

		f.personRetries = true
		_, err := f.turn("echo", "", true)
		require.ErrorContains(t, err, "send a message to continue")
		out, err := f.turn("echo", "next", true)
		require.NoError(t, err)
		assert.Equal(t, "reply:next", out)
		assert.Empty(t, f.store.session.Receipts)
	})
}

// The answer of KeepTurn is lost, and another step keeps a turn before the head
// is read: the turn is kept all the same.
func TestACPChatLostKeepAnswer(t *testing.T) {
	f := newACPChat(t)
	f.store.onKeep = func() error {
		f.store.turns = append(f.store.turns, dagrun.ConversationTurn{TurnID: "other", Step: "implement"})
		return errors.New("connection reset")
	}

	out, err := f.turn("echo", "", true)
	require.NoError(t, err)
	assert.Equal(t, "reply:hello", out)
	assert.Empty(t, f.store.session.Receipts, "the receipt of the turn is settled")
}
