// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/agentturn"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
)

// A turn of a chat step on this host (RFC 040 "Turns"):
//
//	start ─▶ place ─▶ CLI runs ─┬─ exits on its own ─▶ keep ──┐
//	                            └─ timeout, stop, kill ─▶ release
//	                                                          ▼
//	        remove the files and the session state from the CLI's folders
//
// The journal of internal/agentturn records the files before they are placed,
// so that they go also when the turn ends with its process.
//
// The store holds the conversation between turns. A turn copies the files
// of the head into the folder where the CLI reads them, keeps what the CLI
// appended or rewrote, and leaves no file of the conversation behind.

var (
	// errNoConversationStore fails a chat step that runs where Dagu keeps
	// no conversation.
	errNoConversationStore = errors.New("chat: this run keeps no agent conversation, which a chat step needs")
	// errNoConversationFile fails a turn whose CLI wrote no file of the
	// conversation, which then cannot continue.
	errNoConversationFile = errors.New("the CLI wrote no file of its conversation, so the conversation cannot continue")
)

// turnRetryInterval is the time between two tries to start a turn in a
// conversation in which a turn of another DAG-run is active.
const turnRetryInterval = time.Second

// chatTurn is one turn of the conversation of a chat step or of a step that
// names a conversation. A nil chatTurn is the turn of a step that holds no
// conversation: each method then does nothing.
type chatTurn struct {
	conv    dagrun.Conversation
	adapter *agentcli.Conversation
	// activeID is the ID of the turn in the store, and head the head that
	// the turn started on.
	activeID string
	head     dagrun.ConversationHead
	// turn tells the CLI whether it starts or continues the conversation.
	turn   agentcli.Turn
	record dagrun.ConversationTurn
	// cli is the name of the CLI. dir is the folder of the placed files, and
	// placed removes them; both are unset before the files are placed.
	cli    string
	dir    string
	placed *agentturn.Turn
	// exited tells that the CLI exited on its own, with success or failure,
	// and reply is the stdout of a harness.run CLI that did, up to the
	// limit of the step's output.
	exited bool
	reply  string
	// ended tells that the turn was kept or released.
	ended bool
	// log takes the lines about files that stay behind. It never gets the
	// content of a file.
	log io.Writer
}

// startChatTurn starts the turn of the step of e, whose CLI is cli, in the
// conversation that the step continues, in the store of the run, and
// returns nil for a step that holds no conversation. prompt is the prompt
// of the turn: the message that it answers, or the step's own prompt.
// harness tells whether the step is a harness.run step, which places the
// arguments of the turn itself.
func (e *harnessExecutor) startChatTurn(ctx context.Context, cli *agentcli.CLI, prompt string, harness bool) (*chatTurn, error) {
	if !e.step.HoldsConversation() {
		return nil, nil
	}
	var adapter *agentcli.Conversation
	if cli != nil {
		adapter = cli.Conversation
	}
	if adapter == nil || harness && adapter.Args == nil {
		return nil, fmt.Errorf("chat: the provider %q holds no conversation", e.configs[0].name)
	}
	if harness {
		// A reference can resolve to an option that the load could not see.
		var errs []error
		for _, conflict := range adapter.OptionConflicts(e.configs[0].flags, e.configs[0].invocation()) {
			errs = append(errs, fmt.Errorf("chat: with.%s: %w", conflict.Key, conflict.Err))
		}
		if err := errors.Join(errs...); err != nil {
			return nil, err
		}
	}
	rCtx := runtime.GetDAGContext(ctx)
	if rCtx.RunConversations == nil || rCtx.DAG == nil {
		return nil, errNoConversationStore
	}
	dagRun := ir.NewDAGRunRef(rCtx.DAG.Name, rCtx.DAGRunID)
	root := rCtx.RootDAGRun
	if root.Zero() {
		root = dagRun
	}
	name := dagrun.StepConversation(dagRun, e.step)
	label := fmt.Sprintf("the conversation of step %q", e.step.Name)
	if e.step.Conversation != "" {
		label = fmt.Sprintf("the conversation %q", e.step.Conversation)
	}
	// The own conversation of a chat step holds turns of its DAG-run alone.
	// On a worker, the coordinator checks the workspace as it starts the
	// turn.
	if e.step.Conversation != "" && dagRun != root && !dispatch.IsRemoteWorkerID(rCtx.WorkerID) {
		if err := checkRootWorkspace(ctx, rCtx, root, e.step.Conversation); err != nil {
			return nil, err
		}
	}
	conv, err := rCtx.RunConversations.Open(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("chat: open %s: %w", label, err)
	}
	req := dagrun.StartTurnRequest{
		DAGRun: dagRun, AttemptID: rCtx.AttemptID, Step: e.step.Name,
		Stale: dagrun.StaleTurn(rCtx.Attempts, root, dagRun),
	}
	head, err := conv.StartTurn(ctx, req)
	if errors.Is(err, dagrun.ErrConversationBusy) {
		_, _ = fmt.Fprintf(e.stderrWriter(), "chat: waiting for %s, in which another DAG-run runs a turn\n", label)
		head, err = e.awaitTurn(ctx, conv, req, err)
	}
	if err != nil {
		return nil, fmt.Errorf("chat: start a turn of %s: %w", label, err)
	}
	t := &chatTurn{
		conv: conv, adapter: adapter, cli: cli.Name, activeID: head.Active.ID, head: head, log: e.stderrWriter(),
		turn:   agentcli.Turn{Resume: len(head.Files) > 0},
		record: dagrun.ConversationTurn{PromptSource: dagrun.TurnPromptStep, Prompt: prompt},
	}
	if message := e.chatMessage; message != nil {
		t.record.PromptSource, t.record.Sender, t.record.SenderID = dagrun.TurnPromptMessage, message.By, message.ByID
	}
	switch {
	case adapter.NewID != nil:
		t.turn.ID = adapter.NewID(root, name)
	case t.turn.Resume:
		// The names of the files of the head hold the ID that the first
		// turn learned.
		names := make([]string, len(head.Files))
		for i, file := range head.Files {
			names[i] = file.Name
		}
		if t.turn.ID, err = adapter.IDOf(names); err != nil {
			t.release(ctx)
			return nil, fmt.Errorf("chat: %w", err)
		}
	}
	return t, nil
}

// awaitTurn tries to start the turn of req in conv until no other turn is
// active there, the step is stopped, or ctx ends. busy is the error of the
// first try. An error of a wait that ended tells the turn that was active.
// Two turns never wait for each other: a turn has its conversation before its
// CLI starts, and no tool of an agent step runs a turn.
func (e *harnessExecutor) awaitTurn(ctx context.Context, conv dagrun.Conversation, req dagrun.StartTurnRequest, busy error) (dagrun.ConversationHead, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	e.mu.Lock()
	if e.stopRequested {
		cancel()
	}
	e.turnCancel = cancel
	e.mu.Unlock()

	ticker := time.NewTicker(turnRetryInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return dagrun.ConversationHead{}, fmt.Errorf("%w: %w", busy, ctx.Err())
		case <-ticker.C:
		}
		head, err := conv.StartTurn(ctx, req)
		switch {
		case errors.Is(err, dagrun.ErrConversationBusy):
			busy = err
		case err == nil || ctx.Err() == nil:
			return head, err
		}
	}
}

// exit records how the CLI of the turn ended, when its process ended with
// waitErr: on its own, with success or failure, unless Dagu ended it, as
// killed reports. A process that a signal ended did not exit on its own
// either. The record is taken when the wait ends, so a timeout that expires
// later does not change it.
func (t *chatTurn) exit(waitErr error, killed bool) {
	if t == nil || killed {
		return
	}
	t.exited = waitErr == nil
	if err, ok := errors.AsType[*exec.ExitError](waitErr); ok {
		t.exited = err.ExitCode() >= 0
	} else if err, ok := errors.AsType[*guest.ExitError](waitErr); ok {
		t.exited = err.Code >= 0
	}
}

// readReply reads the reply of a harness.run turn from stdout, the stdout
// of its CLI, up to limit bytes.
func (t *chatTurn) readReply(stdout *os.File, limit int) error {
	if t == nil || !t.exited {
		return nil
	}
	// The CLI wrote through the same file offset.
	reply, err := io.ReadAll(io.NewSectionReader(stdout, 0, int64(limit)))
	if err != nil {
		return fmt.Errorf("chat: read the reply: %w", err)
	}
	t.reply = string(reply)
	return nil
}

// turnScript returns the stdin of a turn: the step's stdin for a turn that
// runs the step's prompt, and none for one that answers a message, which
// goes as written.
func (e *harnessExecutor) turnScript() string {
	if e.correction != "" || e.step.HoldsConversation() && e.chatMessage != nil {
		return ""
	}
	return e.script
}

// placeTurn places the conversation of turn for cmd with e.mu released, so
// that a stop does not wait for the copy, and fails with context.Canceled
// when a stop came meanwhile. files are those of the attempt. The caller
// holds e.mu.
func (e *harnessExecutor) placeTurn(ctx context.Context, turn *chatTurn, files *attemptFiles, cmd *exec.Cmd) error {
	if turn == nil {
		return nil
	}
	cmd.Env = turn.environ(cmd.Env)
	e.mu.Unlock()
	dir, err := turn.place(ctx, cmd.Env, cmd.Dir, files)
	e.mu.Lock()
	if err != nil {
		return err
	}
	if e.stopRequested {
		return context.Canceled
	}
	cmd.Dir = dir
	return nil
}

// agentTurn returns the turn for the command of an agent.run CLI, or nil
// for a step that is no chat step.
func (t *chatTurn) agentTurn() *agentcli.Turn {
	if t == nil {
		return nil
	}
	turn := t.turn
	return &turn
}

// args returns the arguments that a harness.run CLI gets after its own.
func (t *chatTurn) args() []string {
	if t == nil {
		return nil
	}
	return t.adapter.Args(t.turn)
}

// environ returns env without the variables that make the CLI select,
// fork, or move a session.
func (t *chatTurn) environ(env []string) []string {
	if t == nil {
		return env
	}
	return slices.DeleteFunc(env, func(entry string) bool {
		key, _, _ := strings.Cut(entry, "=")
		return t.adapter.RefusesEnv(key)
	})
}

// place puts the files of the head where the CLI reads them when it runs
// with env in workDir, and returns the working directory that the CLI runs
// in. A step that is no chat step runs its CLI in workDir. files are those
// of the attempt, which can hold the folder that the CLI reads.
func (t *chatTurn) place(ctx context.Context, env []string, workDir string, files *attemptFiles) (string, error) {
	if t == nil {
		return workDir, nil
	}
	if t.adapter.RealWorkDir {
		var err error
		if workDir, err = realDir(workDir); err != nil {
			return "", fmt.Errorf("chat: resolve the working directory: %w", err)
		}
	}
	placement, err := t.adapter.Place(env, workDir)
	if err != nil {
		return "", fmt.Errorf("chat: place the conversation: %w", err)
	}
	return workDir, t.fill(ctx, agentturn.Files{
		Dir: placement.Dir, StateDir: placement.StateDir, AttemptDir: files.holding(placement.Dir),
	})
}

// realDir returns the absolute path of dir with every symbolic link resolved.
func realDir(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(dir)
}

// placeInSandbox is place for a CLI that runs in a sandbox. The files are in a
// folder of the attempt of files on this host: that of the CLI's config when
// it holds them, or else a private one, which the CLI finds through the shares
// that placeInSandbox returns. So the sandbox keeps nothing of the
// conversation.
func (t *chatTurn) placeInSandbox(ctx context.Context, env []string, workDir string, files *attemptFiles) ([]owner.Share, error) {
	if t == nil {
		return nil, nil
	}
	placement, err := t.adapter.Place(env, workDir)
	if err != nil {
		return nil, fmt.Errorf("chat: place the conversation: %w", err)
	}
	if attempt := files.holding(placement.Dir); attempt != "" {
		return nil, t.fill(ctx, agentturn.Files{Dir: placement.Dir, StateDir: placement.StateDir, AttemptDir: attempt})
	}
	private, err := files.newDir(files.prefix + "chat-")
	if err != nil {
		return nil, fmt.Errorf("chat: make the folder of the conversation: %w", err)
	}
	dir := filepath.Join(private, "conversation")
	if err := t.fill(ctx, agentturn.Files{Dir: dir, AttemptDir: private}); err != nil {
		return nil, err
	}
	shares := []owner.Share{{Path: placement.Dir, Source: dir}}
	if t.adapter.Discard == nil {
		return shares, nil
	}
	for _, name := range t.adapter.Discard(t.turn.ID) {
		state := filepath.Join(private, "state", filepath.FromSlash(name))
		if err := os.MkdirAll(state, 0o700); err != nil {
			return nil, fmt.Errorf("chat: make the folder of the state of the turn: %w", err)
		}
		shares = append(shares, owner.Share{Path: filepath.Join(placement.StateDir, filepath.FromSlash(name)), Source: state})
	}
	return shares, nil
}

// fill records files, the folders of the turn, in the journal of the turns,
// and puts the files of the head in files.Dir.
func (t *chatTurn) fill(ctx context.Context, files agentturn.Files) error {
	files.CLI, files.Conversation = t.cli, t.turn.ID
	var err error
	if t.placed, err = agentturn.NewJournal(config.GetConfig(ctx).Paths.HostDataDir()).Begin(ctx, files); err != nil {
		return fmt.Errorf("chat: %w", err)
	}
	t.dir = files.Dir
	root, err := os.OpenRoot(t.dir)
	if err != nil {
		return fmt.Errorf("chat: open the folder of the conversation: %w", err)
	}
	defer func() { _ = root.Close() }()
	if _, err := t.conv.ReadFiles(ctx, func(file dagrun.ConversationFile, data io.Reader) error {
		return writeConversationFile(root, file.Name, data)
	}); err != nil {
		return fmt.Errorf("chat: place the conversation: %w", err)
	}
	return nil
}

// checkRootWorkspace applies dagrun.CheckTurnWorkspace to a turn of the
// named conversation conversation in a child DAG-run on this host. Without
// a way to read the root DAG-run, the turn is refused.
func checkRootWorkspace(ctx context.Context, rCtx runtime.Context, root ir.DAGRunRef, conversation string) error {
	if rCtx.RunStatuses == nil {
		return fmt.Errorf("chat: the conversation %q cannot continue in a child DAG-run where the workspace of the root DAG-run is unknown", conversation)
	}
	status, err := rCtx.RunStatuses.GetSavedStatus(ctx, root)
	if err != nil {
		return fmt.Errorf("chat: read the root DAG-run of the conversation %q: %w", conversation, err)
	}
	if err := dagrun.CheckTurnWorkspace(conversation, status.Labels, rCtx.DAG.Labels.Strings()); err != nil {
		return fmt.Errorf("chat: %w", err)
	}
	return nil
}

// writeConversationFile writes data to the new file name, a slash path in
// root, owner-only. It never follows a link that the CLI left at name.
func writeConversationFile(root *os.Root, name string, data io.Reader) error {
	rel := filepath.FromSlash(name)
	if err := root.MkdirAll(filepath.Dir(rel), 0o700); err != nil {
		return err
	}
	file, err := root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, data)
	return errors.Join(err, file.Close())
}

// keep keeps the turn of a CLI that exited on its own: what the CLI
// appended to each file of the head, each file it wrote whole, and the
// record of the turn with reply, masked by mask, as is its prompt. A turn
// that cannot be kept keeps nothing and fails. The turn of a CLI that Dagu
// ended keeps nothing. succeeded tells whether the step accepts the turn.
func (t *chatTurn) keep(ctx context.Context, succeeded bool, reply string, mask func(string) string) error {
	if t == nil {
		return nil
	}
	if t.dir == "" || !t.exited {
		t.release(ctx)
		return nil
	}
	// The CLI has exited, so a timeout that expires now does not undo it.
	ctx = context.WithoutCancel(ctx)
	fsys := os.DirFS(t.dir)
	id := t.turn.ID
	if id == "" {
		var err error
		if id, err = t.adapter.FindID(fsys); err != nil {
			t.release(ctx)
			return fmt.Errorf("chat: %w", err)
		}
		t.turn.ID = id
	}
	names, err := t.adapter.Files(fsys, id)
	if err == nil && len(names) == 0 {
		err = errNoConversationFile
	}
	if err != nil {
		t.release(ctx)
		return fmt.Errorf("chat: %w", err)
	}
	updates, closeFiles, err := t.collect(names)
	defer closeFiles()
	if err != nil {
		t.release(ctx)
		return fmt.Errorf("chat: read the files of the conversation: %w", err)
	}
	record := t.record
	record.SessionID = id
	record.Prompt, record.Reply, record.Succeeded = mask(record.Prompt), mask(reply), succeeded
	record.Host, _ = os.Hostname()
	record.EndedAt = time.Now().UTC()
	if _, err := t.conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: t.activeID, Files: updates, Turn: record}); err != nil {
		t.release(ctx)
		return fmt.Errorf("chat: keep the turn: %w", err)
	}
	t.ended = true
	return nil
}

// collect returns the updates of the files names that the CLI holds:
// the bytes past the head of a file whose bytes at the head did not
// change, and each other file whole. Each update reads its file when
// KeepTurn reads it, so one file is open at a time. closeFiles closes the
// files that the updates opened.
func (t *chatTurn) collect(names []string) (updates []dagrun.ConversationFileUpdate, closeFiles func(), err error) {
	var readers []*fileReader
	root, err := os.OpenRoot(t.dir)
	if err != nil {
		return nil, func() {}, err
	}
	closeFiles = func() {
		for _, reader := range readers {
			_ = reader.Close()
		}
		_ = root.Close()
	}
	for _, name := range names {
		update, changed, err := t.fileUpdate(root, name)
		if err != nil {
			return nil, closeFiles, err
		}
		if changed {
			readers = append(readers, update.Data.(*fileReader))
			updates = append(updates, update)
		}
	}
	return updates, closeFiles, nil
}

// fileUpdate returns the update of the file name of the CLI in root, and
// false for a file that the turn did not change.
func (t *chatTurn) fileUpdate(root *os.Root, name string) (dagrun.ConversationFileUpdate, bool, error) {
	reader := &fileReader{root: root, name: filepath.FromSlash(name)}
	update := dagrun.ConversationFileUpdate{Name: name, Data: reader}
	i := slices.IndexFunc(t.head.Files, func(f dagrun.ConversationFile) bool { return f.Name == name })
	if i < 0 {
		return update, true, nil
	}
	at := t.head.Files[i]
	file, err := fileutil.OpenInRoot(root, reader.name)
	if err != nil {
		return update, false, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return update, false, err
	}
	if info.Size() < at.Size {
		return update, true, nil
	}
	hash := sha256.New()
	if _, err := io.CopyN(hash, file, at.Size); err != nil {
		return update, false, err
	}
	if hex.EncodeToString(hash.Sum(nil)) != at.SHA256 {
		return update, true, nil
	}
	// The file is at the end of its bytes at the head.
	update.Append, reader.offset = true, at.Size
	return update, info.Size() > at.Size, nil
}

// fileReader reads the file name of root from offset. It opens the file
// at its first read and closes it at its end.
type fileReader struct {
	root   *os.Root
	name   string
	offset int64
	file   *os.File
	ended  bool
}

func (r *fileReader) Read(p []byte) (int, error) {
	if r.ended {
		return 0, io.EOF
	}
	if r.file == nil {
		file, err := fileutil.OpenInRoot(r.root, r.name)
		if err != nil {
			return 0, err
		}
		if _, err := file.Seek(r.offset, io.SeekStart); err != nil {
			_ = file.Close()
			return 0, err
		}
		r.file = file
	}
	n, err := r.file.Read(p)
	if errors.Is(err, io.EOF) {
		r.ended = true
		_ = r.Close()
	}
	return n, err
}

// Close closes the file while it is open.
func (r *fileReader) Close() error {
	if r.file == nil {
		return nil
	}
	err := r.file.Close()
	r.file = nil
	return err
}

// release ends a turn that keeps nothing, also after the step's timeout
// or stop ended ctx.
func (t *chatTurn) release(ctx context.Context) {
	if t.ended {
		return
	}
	t.ended = true
	if err := t.conv.ReleaseTurn(context.WithoutCancel(ctx), t.activeID); err != nil && !errors.Is(err, dagrun.ErrTurnNotActive) {
		// The next turn of the step replaces a turn left active.
		_, _ = fmt.Fprintf(t.log, "chat: the turn was not released: %v\n", err)
	}
}

// started records pid, the process of the CLI of the turn.
func (t *chatTurn) started(pid int) {
	if t == nil {
		return
	}
	if err := t.placed.Started(pid); err != nil {
		_, _ = fmt.Fprintf(t.log, "chat: the process of the CLI was not recorded: %v\n", err)
	}
}

// close releases a turn that was not kept and removes the files of the
// conversation, the session state, and the folders that the turn made from
// the CLI's folders. What it cannot remove stays in the journal of the
// turns, for the next sweep.
func (t *chatTurn) close(ctx context.Context) {
	if t == nil {
		return
	}
	t.release(ctx)
	if t.placed == nil {
		return
	}
	if err := t.placed.End(ctx); err != nil {
		_, _ = fmt.Fprintf(t.log, "chat: %v\n", err)
	}
}
