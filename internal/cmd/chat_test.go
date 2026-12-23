// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package cmd

import (
	"bytes"
	"context"
	"errors"
	"os/user"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/launcher"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	fileproc "github.com/dagucloud/dagu/v2/internal/persis/file/proc"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/queue"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	chatTestRoot  = ir.NewDAGRunRef("deploy", "run-1")
	chatTestChild = ir.NewDAGRunRef("child", "child-1")
)

// show prints what the person and the agent wrote, then the step's state.
func TestChatShow(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.writeRun(t, chatTestRoot, ir.DAGRunRef{}, chatTestNodes())
	f.writeMessages(t, chatTestRoot, ir.DAGRunRef{}, "reply 1")

	require.NoError(t, runChatShow(f.context(t, chatShowCommand(), ""), []string{"deploy"}))

	assert.Equal(t, "user:\nPropose a plan.\n\nassistant:\nreply 1\n\nStep plan waits for a message.\n", f.output.String())
}

// send stores the message, runs the resumed run's retry to its end, and
// prints the reply of the turn it ran.
func TestChatSend(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.writeRun(t, chatTestRoot, ir.DAGRunRef{}, chatTestNodes())
	f.writeMessages(t, chatTestRoot, ir.DAGRunRef{}, "reply 1")
	f.onRun = func(launcher.CmdSpec) {
		assert.Len(t, f.watches(t), 1, "a watch guards the message until the retry exits")
		node := f.node(t, chatTestRoot, ir.DAGRunRef{})
		require.NotNil(t, node.Chat.PendingMessage())
		assert.Equal(t, "Take plan B.", node.Chat.PendingMessage().Content)
		assert.Equal(t, "local-operator", node.Chat.PendingMessage().By)
		f.runTurn(t, chatTestRoot, ir.DAGRunRef{}, "Take plan B.", "reply 2")
	}

	require.NoError(t, runChatSend(f.context(t, chatSendCommand(), ""), []string{"deploy", "Take plan B."}, f.deps()))

	assert.Empty(t, f.watches(t))
	require.Len(t, f.specs, 1)
	assert.Contains(t, f.specs[0].Args, "--run-id=run-1")
	assert.Equal(t, "assistant:\nreply 2\n\nStep plan waits for a message.\n", f.output.String())
}

// send prints the reply of a turn of an ask_user step that asked nothing,
// which ended the conversation.
func TestChatSendAskUserEnds(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	nodes := func() []*ir.Node {
		nodes := chatTestNodes()
		nodes[0].Step.Chat, nodes[0].Step.AskUser = false, true
		return nodes
	}
	f.writeRun(t, chatTestRoot, ir.DAGRunRef{}, nodes())
	f.writeMessages(t, chatTestRoot, ir.DAGRunRef{}, "Which database?")
	f.onRun = func(launcher.CmdSpec) {
		f.runTurn(t, chatTestRoot, ir.DAGRunRef{}, "Postgres.", "Done.")
		attempt := f.attempt(t, chatTestRoot, ir.DAGRunRef{})
		status, err := attempt.ReadStatusUncached(t.Context())
		require.NoError(t, err)
		status.Status = ir.Succeeded
		status.Nodes = nodes()
		status.Nodes[0].Status = ir.NodeSucceeded
		status.Nodes[0].Chat = &ir.NodeChat{EndedAt: "2026-12-20T00:00:00Z"}
		writeChatStatus(t, attempt, *status)
	}

	require.NoError(t, runChatSend(f.context(t, chatSendCommand(), ""), []string{"deploy", "Postgres."}, f.deps()))
	assert.Equal(t, "assistant:\nDone.\n\nThe chat of step plan has ended.\n", f.output.String())
}

// A message to a chat step of a sub DAG-run, and the end of its chat, resume
// the root through the step that called it.
func TestChatSubDAGRun(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	call := &ir.Node{
		Step:    ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: chatTestChild.Name}},
		Status:  ir.NodeWaiting,
		SubRuns: []ir.SubDAGRun{{DAGRunID: chatTestChild.ID, DAGName: chatTestChild.Name}},
	}
	f.writeRun(t, chatTestRoot, ir.DAGRunRef{}, []*ir.Node{call})
	f.writeRun(t, chatTestChild, chatTestRoot, chatTestNodes())
	f.writeMessages(t, chatTestChild, chatTestRoot, "reply 1")
	f.onRun = func(launcher.CmdSpec) {
		f.runTurn(t, chatTestChild, chatTestRoot, "Take plan B.", "reply 2")
		attempt := f.attempt(t, chatTestRoot, ir.DAGRunRef{})
		root, err := attempt.ReadStatusUncached(t.Context())
		require.NoError(t, err)
		root.Status = ir.Waiting
		writeChatStatus(t, attempt, *root)
	}

	ctx := f.context(t, chatSendCommand(), chatTestChild.ID)
	require.NoError(t, runChatSend(ctx, []string{"deploy", "Take plan B."}, f.deps()))
	require.Len(t, f.specs, 1)
	assert.Contains(t, f.specs[0].Args, "--run-id=run-1")
	assert.Contains(t, f.specs[0].Args, "--step=call")
	assert.Contains(t, f.output.String(), "assistant:\nreply 2\n")

	f.onRun = nil
	f.output.Reset()
	require.NoError(t, runChatEnd(f.context(t, chatEndCommand(), chatTestChild.ID), []string{"deploy"}, f.deps()))
	require.Len(t, f.specs, 2)
	assert.Contains(t, f.specs[1].Args, "--run-id=run-1")
	assert.Contains(t, f.specs[1].Args, "--step=call")
	assert.Equal(t, "Ended the chat of step plan; DAG-run resumed.\n", f.output.String())
	assert.Equal(t, ir.NodeSucceeded, f.node(t, chatTestChild, chatTestRoot).Status)
}

// A root that the rules place on a worker cannot resume in the foreground,
// so ending the chat of its sub DAG-run is refused and leaves the chat open.
func TestChatSubDAGRunOnWorker(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	call := &ir.Node{
		Step:    ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: chatTestChild.Name}},
		Status:  ir.NodeWaiting,
		SubRuns: []ir.SubDAGRun{{DAGRunID: chatTestChild.ID, DAGName: chatTestChild.Name}},
	}
	f.writeRun(t, chatTestRoot, ir.DAGRunRef{}, []*ir.Node{call}, func(dag *ir.DAG) {
		dag.WorkerSelector = map[string]string{"gpu": "true"}
	})
	f.writeRun(t, chatTestChild, chatTestRoot, chatTestNodes())
	ctx := f.context(t, chatEndCommand(), chatTestChild.ID)
	ctx.Config.Coordinator.Enabled = true

	err := runChatEnd(ctx, []string{"deploy"}, f.deps())

	require.ErrorContains(t, err, "runs on a worker")
	assert.Empty(t, f.specs)
	assert.False(t, f.node(t, chatTestChild, chatTestRoot).Chat.Ended())
}

// A sub DAG-run on a worker of its own needs a worker to resume. While none is
// up, its root is not run, and the scheduler resumes both later.
func TestChatSubDAGRunWithoutWorker(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	call := &ir.Node{
		Step:    ir.Step{Name: "call", SubDAG: &ir.SubDAG{Name: chatTestChild.Name}},
		Status:  ir.NodeWaiting,
		SubRuns: []ir.SubDAGRun{{DAGRunID: chatTestChild.ID, DAGName: chatTestChild.Name}},
	}
	f.writeRun(t, chatTestRoot, ir.DAGRunRef{}, []*ir.Node{call})
	f.writeRun(t, chatTestChild, chatTestRoot, chatTestNodes())
	attempt := f.attempt(t, chatTestChild, chatTestRoot)
	status, err := attempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	status.ClaimKey = "child-claim"
	writeChatStatus(t, attempt, *status)
	ctx := f.context(t, chatSendCommand(), chatTestChild.ID)
	ctx.Persistence.WorkerHeartbeatStore = store.NewWorkerHeartbeatStore(file.NewCollection(t.TempDir()))

	require.NoError(t, runChatSend(ctx, []string{"deploy", "Take plan B."}, f.deps()))

	assert.Empty(t, f.specs)
	assert.Equal(t, "Sent the message to step plan; the scheduler resumes the DAG-run once a worker is up.\n", f.output.String())
	assert.NotNil(t, f.node(t, chatTestChild, chatTestRoot).Chat.PendingMessage())
	watches := f.watches(t)
	require.Len(t, watches, 1)
	assert.False(t, watches[0].Due.After(time.Now()))
}

// dag.enqueue stores its child as a DAG-run of its own. Ending the chat of
// the child resumes the child alone, as a root: in the foreground, or
// through its queue when one is configured.
func TestChatEnqueuedSubDAGRun(t *testing.T) {
	t.Parallel()
	for name, queued := range map[string]bool{"foreground": false, "queue": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newChatFixture(t)
			enqueue := &ir.Node{
				Step:    ir.Step{Name: "enqueue"},
				Status:  ir.NodeSucceeded,
				SubRuns: []ir.SubDAGRun{{DAGRunID: chatTestChild.ID, DAGName: chatTestChild.Name}},
			}
			f.writeRun(t, chatTestRoot, ir.DAGRunRef{}, []*ir.Node{enqueue})
			f.writeRun(t, chatTestChild, ir.DAGRunRef{}, chatTestNodes())
			ctx := f.context(t, chatEndCommand(), chatTestChild.ID)
			queueStore := &chatQueueStore{}
			if queued {
				ctx.Config.Queues = config.Queues{Enabled: true, Config: []config.QueueConfig{{Name: chatTestChild.Name}}}
				ctx.Persistence.QueueStore = queueStore
			}

			require.NoError(t, runChatEnd(ctx, []string{"deploy"}, f.deps()))

			if queued {
				assert.Empty(t, f.specs)
				assert.Equal(t, []ir.DAGRunRef{chatTestChild}, queueStore.enqueued)
				assert.Equal(t, "Ended the chat of step plan; DAG-run queued for resume.\n", f.output.String())
				return
			}
			require.Len(t, f.specs, 1)
			assert.Contains(t, f.specs[0].Args, "--run-id=child-1")
			assert.Equal(t, "Ended the chat of step plan; DAG-run resumed.\n", f.output.String())
		})
	}
}

// A chat command finds the run of a library DAG by the path of its file, as
// start records it: the step is found and is no chat step.
func TestChatLibraryRun(t *testing.T) {
	t.Parallel()
	h := newNamespacesHome(t, true)
	path := h.write(t, "library/score.yaml", "steps:\n  - name: work\n    run: echo ok\n")
	_, _, err := h.runDagu(t, []*cobra.Command{Start()}, "start", "--run-id=lib-1", path)
	require.NoError(t, err)

	_, _, err = h.runDagu(t, []*cobra.Command{Chat()}, "chat", "show", "--run-id=lib-1", "--step=work", path)

	require.ErrorIs(t, err, dagrun.ErrNotChatStep)
}

// A retry that fails before it claims the run leaves the step waiting for a
// message, as it was.
func TestChatSendRetryFails(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.writeRun(t, chatTestRoot, ir.DAGRunRef{}, chatTestNodes())
	f.runErr = errors.New("exec failed")

	err := runChatSend(f.context(t, chatSendCommand(), ""), []string{"deploy", "Take plan B."}, f.deps())
	require.ErrorIs(t, err, f.runErr)

	node := f.node(t, chatTestRoot, ir.DAGRunRef{})
	assert.Equal(t, ir.NodeWaiting, node.Status)
	assert.Nil(t, node.Chat.PendingMessage())
	status, err := f.attempt(t, chatTestRoot, ir.DAGRunRef{}).ReadStatus(t.Context())
	require.NoError(t, err)
	assert.Equal(t, ir.Waiting, status.Status)
	assert.Empty(t, f.watches(t), "no resume is owed for an undone message")
}

// A turn that claims the run and fails is not undone: send and end print the
// state of the step and fail, as dagu retry does.
func TestChatTurnFails(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		run   func(t *testing.T, f *chatFixture) error
		state string
	}{
		"send": {
			run: func(t *testing.T, f *chatFixture) error {
				return runChatSend(f.context(t, chatSendCommand(), ""), []string{"deploy", "Take plan B."}, f.deps())
			},
			state: "Step plan is " + ir.NodeFailed.String() + ".\n",
		},
		"end": {
			run: func(t *testing.T, f *chatFixture) error {
				return runChatEnd(f.context(t, chatEndCommand(), ""), []string{"deploy"}, f.deps())
			},
			state: "The chat of step plan has ended.\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newChatFixture(t)
			f.writeRun(t, chatTestRoot, ir.DAGRunRef{}, chatTestNodes())
			f.runErr = errors.New("exit status 1")
			f.onRun = func(launcher.CmdSpec) {
				attempt := f.attempt(t, chatTestRoot, ir.DAGRunRef{})
				status, err := attempt.ReadStatusUncached(t.Context())
				require.NoError(t, err)
				status.Status = ir.Failed
				status.Nodes[0].Status = ir.NodeFailed
				writeChatStatus(t, attempt, *status)
			}

			err := tc.run(t, f)

			require.ErrorIs(t, err, f.runErr)
			assert.Equal(t, tc.state, f.output.String())
			assert.Equal(t, ir.NodeFailed, f.node(t, chatTestRoot, ir.DAGRunRef{}).Status)
		})
	}
}

// A root DAG-run whose queue is configured is queued for resume, not run.
func TestChatSendQueued(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.writeRun(t, chatTestRoot, ir.DAGRunRef{}, chatTestNodes())
	queueStore := &chatQueueStore{}
	ctx := f.context(t, chatSendCommand(), "")
	ctx.Config.Queues = config.Queues{Enabled: true, Config: []config.QueueConfig{{Name: chatTestRoot.Name}}}
	ctx.Persistence.QueueStore = queueStore

	require.NoError(t, runChatSend(ctx, []string{"deploy", "Take plan B."}, f.deps()))

	assert.Empty(t, f.specs)
	assert.Equal(t, []ir.DAGRunRef{chatTestRoot}, queueStore.enqueued)
	assert.Equal(t, "Sent the message to step plan; DAG-run queued for resume.\n", f.output.String())
	require.NotNil(t, f.node(t, chatTestRoot, ir.DAGRunRef{}).Chat.PendingMessage())
}

type chatQueueStore struct {
	queue.QueueStore
	enqueued []ir.DAGRunRef
}

func (s *chatQueueStore) Enqueue(_ context.Context, _ string, _ queue.QueuePriority, ref ir.DAGRunRef) error {
	s.enqueued = append(s.enqueued, ref)
	return nil
}

type chatFixture struct {
	repo   *persis.DAGRunRepository
	procs  *persis.ProcRepository
	output *bytes.Buffer
	specs  []launcher.CmdSpec
	// onRun stands for the retry process.
	onRun  func(spec launcher.CmdSpec)
	runErr error
}

func newChatFixture(t *testing.T) *chatFixture {
	t.Helper()
	return &chatFixture{
		repo: persis.NewDAGRunRepository(filedagrun.NewStore(t.TempDir()), nil, persis.DAGRunRepositoryOptions{
			ResumeWatches: store.NewResumeWatchStore(file.NewCollection(t.TempDir())),
		}),
		procs:  persis.NewProcRepository(fileproc.New(t.TempDir())),
		output: &bytes.Buffer{},
	}
}

func (f *chatFixture) context(t *testing.T, command *cobra.Command, subRunID string) *Context {
	t.Helper()
	require.NoError(t, command.Flags().Set(chatRunIDFlag.name, chatTestRoot.ID))
	require.NoError(t, command.Flags().Set(chatStepFlag.name, "plan"))
	if subRunID != "" {
		require.NoError(t, command.Flags().Set(chatSubRunIDFlag.name, subRunID))
	}
	command.SetOut(f.output)
	return &Context{
		Context:     t.Context(),
		Command:     command,
		Config:      &config.Config{},
		Persistence: Persistence{DAGRunRepository: f.repo, ProcRepository: f.procs},
	}
}

func (f *chatFixture) watches(t *testing.T) []dagrun.ResumeWatch {
	t.Helper()
	watches, err := f.repo.ResumeWatches().List(t.Context())
	require.NoError(t, err)
	return watches
}

func (f *chatFixture) deps() chatDeps {
	return chatDeps{
		now: func() time.Time { return time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC) },
		currentUser: func() (*user.User, error) {
			return &user.User{Uid: "501", Username: "local-operator"}, nil
		},
		run: func(_ context.Context, spec launcher.CmdSpec) error {
			f.specs = append(f.specs, spec)
			if f.onRun != nil {
				f.onRun(spec)
			}
			return f.runErr
		},
	}
}

// writeRun records a waiting DAG-run ref with nodes, as a sub DAG-run of
// root when root is set. edits change the DAG of the run.
func (f *chatFixture) writeRun(t *testing.T, ref, root ir.DAGRunRef, nodes []*ir.Node, edits ...func(*ir.DAG)) {
	t.Helper()
	dag := &ir.DAG{Name: ref.Name}
	for _, node := range nodes {
		dag.Steps = append(dag.Steps, node.Step)
	}
	for _, edit := range edits {
		edit(dag)
	}
	attempt, err := f.repo.CreateAttempt(t.Context(), dag, time.Now(), ref.ID, persis.DAGRunCreateAttemptOptions{RootDAGRun: root})
	require.NoError(t, err)
	writeChatStatus(t, attempt, ir.DAGRunStatus{
		Name: ref.Name, DAGRunID: ref.ID, AttemptID: attempt.ID(), Root: root, Parent: root,
		Status: ir.Waiting, FinishedAt: "2026-12-20T00:00:00Z", Nodes: nodes,
	})
}

func writeChatStatus(t *testing.T, attempt dagrun.Attempt, status ir.DAGRunStatus) {
	t.Helper()
	require.NoError(t, attempt.Open(t.Context()))
	require.NoError(t, attempt.Write(t.Context(), status))
	require.NoError(t, attempt.Close(t.Context()))
}

// writeMessages stores a first turn of plan that replied reply.
func (f *chatFixture) writeMessages(t *testing.T, ref, root ir.DAGRunRef, reply string) {
	t.Helper()
	require.NoError(t, f.attempt(t, ref, root).WriteStepMessages(t.Context(), "plan", []ir.LLMMessage{
		{Role: ir.LLMRoleSystem, Content: "You plan."},
		{Role: ir.LLMRoleUser, Content: "Propose a plan."},
		{Role: ir.LLMRoleAssistant, Content: reply},
	}))
}

// runTurn does what the retry of a message does: the step answers message
// with reply and waits again.
func (f *chatFixture) runTurn(t *testing.T, ref, root ir.DAGRunRef, message, reply string) {
	t.Helper()
	attempt := f.attempt(t, ref, root)
	messages, err := attempt.ReadStepMessages(t.Context(), "plan")
	require.NoError(t, err)
	messages = append(messages,
		ir.LLMMessage{Role: ir.LLMRoleUser, Content: message},
		ir.LLMMessage{Role: ir.LLMRoleAssistant, Content: reply},
	)
	require.NoError(t, attempt.WriteStepMessages(t.Context(), "plan", messages))
	status, err := attempt.ReadStatusUncached(t.Context())
	require.NoError(t, err)
	status.Status = ir.Waiting
	status.Nodes = chatTestNodes()
	writeChatStatus(t, attempt, *status)
}

func (f *chatFixture) node(t *testing.T, ref, root ir.DAGRunRef) *ir.Node {
	t.Helper()
	status, err := f.attempt(t, ref, root).ReadStatus(t.Context())
	require.NoError(t, err)
	node, err := status.NodeByName("plan")
	require.NoError(t, err)
	return node
}

func (f *chatFixture) attempt(t *testing.T, ref, root ir.DAGRunRef) dagrun.Attempt {
	t.Helper()
	var (
		attempt dagrun.Attempt
		err     error
	)
	if root.Zero() {
		attempt, err = f.repo.FindAttempt(t.Context(), ref)
	} else {
		attempt, err = f.repo.FindSubAttempt(t.Context(), root, ref.ID)
	}
	require.NoError(t, err)
	return attempt
}

// chatTestNodes returns a waiting chat.completion chat step plan and a step
// that depends on it.
func chatTestNodes() []*ir.Node {
	return []*ir.Node{
		{Step: ir.Step{Name: "plan", Chat: true, ExecutorConfig: ir.ExecutorConfig{Type: ir.ExecutorTypeChat}}, Status: ir.NodeWaiting},
		{Step: ir.Step{Name: "next", Depends: []string{"plan"}}, Status: ir.NodeNotStarted},
	}
}
