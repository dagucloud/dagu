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
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// A turn of a chat step on this host (RFC 040 "Turns"):
//
//	start ─▶ place ─▶ CLI runs ─┬─ exits on its own ─▶ keep ──┐
//	                            └─ timeout, stop, kill ─▶ release
//	                                                          ▼
//	        remove the files and the session state from the CLI's folders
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
	// dir is the folder of the placed files, or "" before they are placed.
	// made is the topmost folder of dir, dir included, that the turn made,
	// or "" when dir was there. stateDir is the folder of the session state
	// that no turn keeps, or "" for none.
	dir      string
	made     string
	stateDir string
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
	if e.step.Conversation != "" && dagRun != root {
		if err := checkRootWorkspace(ctx, rCtx, root, label); err != nil {
			return nil, err
		}
	}
	conv, err := rCtx.RunConversations.Open(ctx, name)
	if err != nil {
		return nil, fmt.Errorf("chat: open %s: %w", label, err)
	}
	head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{
		DAGRun: dagRun, AttemptID: rCtx.AttemptID, Step: e.step.Name,
		Stale: func(ctx context.Context, active dagrun.ActiveTurn) (bool, error) {
			return dagrun.StaleTurn(ctx, rCtx.Attempts, root, dagRun, active)
		},
	})
	if err != nil {
		return nil, fmt.Errorf("chat: start a turn of %s: %w", label, err)
	}
	t := &chatTurn{
		conv: conv, adapter: adapter, activeID: head.Active.ID, head: head, log: e.stderrWriter(),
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

// exit records how the CLI of the turn ended, when its process ended with
// waitErr: on its own, with success or failure, unless Dagu ended it, as
// killed reports. A process that a signal ended did not exit on its own
// either. The record is taken when the wait ends, so a timeout that expires
// later does not change it.
func (t *chatTurn) exit(waitErr error, killed bool) {
	if t == nil || killed {
		return
	}
	exitErr, ok := errors.AsType[*exec.ExitError](waitErr)
	t.exited = waitErr == nil || ok && exitErr.ExitCode() >= 0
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
	if e.step.HoldsConversation() && e.chatMessage != nil {
		return ""
	}
	return e.script
}

// placeTurn places the conversation of turn for cmd with e.mu released, so
// that a stop does not wait for the copy, and fails with context.Canceled
// when a stop came meanwhile. The caller holds e.mu.
func (e *harnessExecutor) placeTurn(ctx context.Context, turn *chatTurn, cmd *exec.Cmd) error {
	if turn == nil {
		return nil
	}
	cmd.Env = turn.environ(cmd.Env)
	e.mu.Unlock()
	dir, err := turn.place(ctx, cmd.Env, cmd.Dir)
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
// in. A step that is no chat step runs its CLI in workDir.
func (t *chatTurn) place(ctx context.Context, env []string, workDir string) (string, error) {
	if t == nil {
		return workDir, nil
	}
	placement, err := t.adapter.Place(env, workDir)
	if err != nil {
		return "", fmt.Errorf("chat: place the conversation: %w", err)
	}
	t.made = missingFolder(placement.Dir)
	if err := os.MkdirAll(placement.Dir, 0o700); err != nil {
		return "", fmt.Errorf("chat: make the folder of the conversation: %w", err)
	}
	t.dir, t.stateDir = placement.Dir, placement.StateDir
	// Files of a turn that ended with its host go first, so that the CLI
	// reads the head alone.
	if err := errors.Join(t.removeFiles(), t.removeState()); err != nil {
		return "", fmt.Errorf("chat: %w", err)
	}
	root, err := os.OpenRoot(t.dir)
	if err != nil {
		return "", fmt.Errorf("chat: open the folder of the conversation: %w", err)
	}
	defer func() { _ = root.Close() }()
	if _, err := t.conv.ReadFiles(ctx, func(file dagrun.ConversationFile, data io.Reader) error {
		return writeConversationFile(root, file.Name, data)
	}); err != nil {
		return "", fmt.Errorf("chat: place the conversation: %w", err)
	}
	return placement.WorkDir, nil
}

// checkRootWorkspace refuses a turn of a child DAG-run whose workspace is
// not that of its root DAG-run root. The turn resumes what every earlier
// turn of the conversation saw, and its reply is readable wherever the child
// DAG-run is. Without a way to read the root DAG-run, the turn is refused.
func checkRootWorkspace(ctx context.Context, rCtx runtime.Context, root ir.DAGRunRef, label string) error {
	if rCtx.RunStatuses == nil {
		return fmt.Errorf("chat: %s cannot continue in a child DAG-run where the workspace of the root DAG-run is unknown", label)
	}
	status, err := rCtx.RunStatuses.GetSavedStatus(ctx, root)
	if err != nil {
		return fmt.Errorf("chat: read the root DAG-run of %s: %w", label, err)
	}
	rootWorkspace, rootState := workspace.WorkspaceLabelFromLabels(ir.NewLabels(status.Labels))
	runWorkspace, runState := workspace.WorkspaceLabelFromLabels(rCtx.DAG.Labels)
	if rootState != runState || rootWorkspace != runWorkspace {
		return fmt.Errorf("chat: %s belongs to the workspace %q of the root DAG-run, and this DAG-run is in the workspace %q",
			label, rootWorkspace, runWorkspace)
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

// close releases a turn that was not kept and removes the files of the
// conversation, the session state, and the folders that the turn made from
// the CLI's folders. What it cannot remove, the next turn of the step on
// this host removes.
func (t *chatTurn) close(ctx context.Context) {
	if t == nil {
		return
	}
	t.release(ctx)
	if t.dir == "" {
		return
	}
	if err := errors.Join(t.removeFiles(), t.removeState()); err != nil {
		_, _ = fmt.Fprintf(t.log, "chat: %v\n", err)
	}
	t.removeMadeFolders()
}

// missingFolder returns the topmost folder of the path dir, dir included,
// that does not exist, or "" when dir exists.
func missingFolder(dir string) string {
	missing := ""
	for {
		if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
			return missing
		}
		missing = dir
		parent := filepath.Dir(dir)
		if parent == dir {
			return missing
		}
		dir = parent
	}
}

// removeMadeFolders removes the folders that the turn made for its files,
// the deepest first. It stops at the first one that is not empty, which
// the CLI or a turn of another step still uses.
func (t *chatTurn) removeMadeFolders() {
	if t.made == "" {
		return
	}
	base := filepath.Dir(t.made)
	rel, err := filepath.Rel(base, t.dir)
	if err != nil {
		return
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return
	}
	defer func() { _ = root.Close() }()
	for ; rel != "."; rel = filepath.Dir(rel) {
		if fileutil.RemoveInRoot(root, rel) != nil {
			return
		}
	}
}

// removeFiles removes the files of the conversation from the CLI's folder,
// and each folder that they leave empty. It never follows a link: the
// adapter lists regular files alone.
func (t *chatTurn) removeFiles() error {
	if t.turn.ID == "" {
		// The CLI chooses the ID, so no file names one before the CLI ran,
		// and a turn that learned none holds no file that Dagu can tell.
		return nil
	}
	names, err := t.adapter.Files(os.DirFS(t.dir), t.turn.ID)
	if err != nil {
		return fmt.Errorf("list the files of the conversation in %s: %w", t.dir, err)
	}
	if len(names) == 0 {
		return nil
	}
	root, err := os.OpenRoot(t.dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	var errs []error
	folders := map[string]bool{}
	for _, name := range names {
		if err := fileutil.RemoveInRoot(root, filepath.FromSlash(name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			folders[dir] = true
		}
	}
	// The deepest folder goes first. One that holds another file stays.
	deepest := slices.SortedFunc(maps.Keys(folders), func(a, b string) int {
		return strings.Count(b, "/") - strings.Count(a, "/")
	})
	for _, dir := range deepest {
		_ = fileutil.RemoveInRoot(root, filepath.FromSlash(dir))
	}
	if len(errs) > 0 {
		return fmt.Errorf("the files of the conversation in %s were not all removed: %w", t.dir, errors.Join(errs...))
	}
	return nil
}

// removeState removes the folders of the session state that no turn keeps.
// It never follows a link: a link in place of a folder is removed, not the
// folder that it names.
func (t *chatTurn) removeState() error {
	if t.adapter.Discard == nil || t.stateDir == "" || t.turn.ID == "" {
		return nil
	}
	root, err := os.OpenRoot(t.stateDir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	var errs []error
	for _, dir := range t.adapter.Discard(t.turn.ID) {
		dir = filepath.FromSlash(dir)
		// A folder that a link holds is not the CLI's own, and RemoveAll
		// would follow the link.
		linked, err := linkAbove(root, dir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if linked {
			continue
		}
		if err := fileutil.RemoveAllInRoot(root, dir); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("the session state in %s was not all removed: %w", t.stateDir, errors.Join(errs...))
	}
	return nil
}

// linkAbove reports whether a folder above name in root is a link.
func linkAbove(root *os.Root, name string) (bool, error) {
	for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
		info, err := root.Lstat(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			return true, nil
		}
	}
	return false, nil
}
