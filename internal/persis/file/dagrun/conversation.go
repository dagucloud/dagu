// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
)

// A conversation is stored in its root DAG-run's directory:
//
//	conversations/<key>/
//	  .lock          locked while the head changes; holds no state
//	  head.json      the head, replaced whole under the lock
//	  turns.jsonl    one line per turn; the head names its kept length
//	  files/<turn>/  the files that the turn wrote whole, named by a hash
//
// Moving head.json keeps a turn. A turn appends to a file in place, past
// the length at the head, and writes a whole file in the directory of its
// own number, which no head names yet, so until head.json moves every file
// still holds its bytes at the head. Hashed names keep names that differ
// only in letter case apart where the file system ignores case.
const (
	conversationsDir         = "conversations"
	conversationHeadFile     = "head.json"
	conversationTurnsFile    = "turns.jsonl"
	conversationFilesDir     = "files"
	conversationLockFile     = ".lock"
	conversationFileMode     = 0o600
	conversationDirMode      = 0o700
	conversationLockInterval = 50 * time.Millisecond
	// conversationKeyHashLen and fileKeyLen are the hex digits of SHA-256
	// that name a conversation's directory and a stored file.
	conversationKeyHashLen = 16
	fileKeyLen             = 32
)

var (
	_ dagrun.ConversationStore   = (*ConversationStore)(nil)
	_ dagrun.SessionConversation = (*conversation)(nil)
)

// ConversationStore keeps the conversations of the root DAG-runs of a run
// store in the runs' directories, so that deleting a run deletes them.
type ConversationStore struct {
	runs    *Store
	maxSize int64
}

// NewConversationStore returns a store that keeps conversations in the
// directories of the runs of runs. The files of one conversation hold at
// most maxSize bytes.
func NewConversationStore(runs *Store, maxSize int64) *ConversationStore {
	return &ConversationStore{runs: runs, maxSize: maxSize}
}

// Open implements dagrun.ConversationStore.
func (s *ConversationStore) Open(ctx context.Context, root ir.DAGRunRef, name string) (dagrun.Conversation, error) {
	if name == "" {
		return nil, errors.New("a conversation needs a name")
	}
	dataRoot := s.runs.dataRoot(root.Name)
	run, err := dataRoot.FindByDAGRunID(ctx, root.ID)
	if err != nil {
		return nil, err
	}
	return runConversations{runDir: run.baseDir, maxSize: s.maxSize}.Open(ctx, name)
}

// Of implements dagrun.ConversationStore for the directory of an attempt
// of a store of this package.
func (s *ConversationStore) Of(dir string) (dagrun.RunConversations, error) {
	if dir == "" {
		return nil, errors.New("the attempt keeps no run directory that holds conversations")
	}
	// An attempt is a folder of its run. A child DAG-run is a folder of the
	// sub-run folder of its root DAG-run, whatever its depth.
	runDir := filepath.Dir(dir)
	if parent := filepath.Dir(runDir); slices.Contains([]string{SubDAGRunsDir, LegacySubDAGRunsDir}, filepath.Base(parent)) {
		runDir = filepath.Dir(parent)
	}
	if !strings.HasPrefix(filepath.Base(runDir), DAGRunDirPrefix) {
		return nil, fmt.Errorf("the attempt directory %s is in no DAG-run directory", dir)
	}
	return runConversations{runDir: runDir, maxSize: s.maxSize}, nil
}

// runConversations are the conversations kept in the run directory runDir.
type runConversations struct {
	runDir  string
	maxSize int64
}

// Open implements dagrun.RunConversations.
func (r runConversations) Open(_ context.Context, name string) (dagrun.Conversation, error) {
	if name == "" {
		return nil, errors.New("a conversation needs a name")
	}
	return &conversation{
		name:    name,
		runDir:  r.runDir,
		dir:     filepath.Join(r.runDir, conversationsDir, conversationKey(name)),
		maxSize: r.maxSize,
	}, nil
}

// conversation is a conversation stored in dir, in the run directory runDir.
type conversation struct {
	name    string
	runDir  string
	dir     string
	maxSize int64
}

// headRecord is the content of head.json.
type headRecord struct {
	Turns int `json:"turns"`
	// TurnsSize is the length of turns.jsonl that the kept turns fill.
	TurnsSize int64 `json:"turnsSize"`
	// LastTurnID is the ID of the last kept turn.
	LastTurnID string             `json:"lastTurnId,omitempty"`
	Active     *dagrun.ActiveTurn `json:"active,omitempty"`
	Files      []fileRecord       `json:"files,omitempty"`
	// Session is the session of an agent that keeps its own.
	Session *dagrun.ConversationSession `json:"session,omitempty"`
}

// fileRecord is a file of the conversation at the head.
type fileRecord struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
	// HashState is the state of the SHA-256 hash after the file's bytes, so
	// that a turn that appends hashes its own bytes alone.
	HashState []byte `json:"hashState"`
	// Turn is the number of the turn that wrote the file whole, which names
	// its directory under files/.
	Turn int `json:"turn"`
}

func (c *conversation) Head(context.Context) (dagrun.ConversationHead, error) {
	head, err := c.readHead()
	if err != nil {
		return dagrun.ConversationHead{}, err
	}
	return head.public(), nil
}

func (c *conversation) StartTurn(ctx context.Context, req dagrun.StartTurnRequest) (dagrun.ConversationHead, error) {
	if err := c.create(); err != nil {
		return dagrun.ConversationHead{}, err
	}
	unlock, err := c.lock(ctx)
	if err != nil {
		return dagrun.ConversationHead{}, err
	}
	defer unlock()

	head, err := c.readHead()
	if err != nil {
		return dagrun.ConversationHead{}, err
	}
	if head.Turns == 0 && head.Active == nil {
		// Before the first head, the conversation's directory is limited to
		// its owner, and its entries reach stable storage. A start that
		// fails here writes no head, so the next start does both again.
		if err := fileutil.RestrictToOwner(c.dir); err != nil {
			return dagrun.ConversationHead{}, fmt.Errorf("restrict conversation %q: %w", c.name, err)
		}
		if err := c.syncEntries(); err != nil {
			return dagrun.ConversationHead{}, err
		}
	}
	if head.Active != nil {
		stale := false
		if req.Stale != nil {
			if stale, err = req.Stale(ctx, *head.Active); err != nil {
				return dagrun.ConversationHead{}, err
			}
		}
		if !stale {
			return dagrun.ConversationHead{}, fmt.Errorf("%w: conversation %q, step %q", dagrun.ErrConversationBusy, c.name, head.Active.Step)
		}
	}
	head.Active = &dagrun.ActiveTurn{
		ID:        rand.Text(),
		DAGRun:    req.DAGRun,
		AttemptID: req.AttemptID,
		Step:      req.Step,
		StartedAt: time.Now().UTC(),
	}
	if err := c.writeHead(head); err != nil {
		// The new head may be in place, its directory alone unsynced, and
		// then the turn has started. A crash that brings the old head back
		// only makes keeping the turn fail.
		if landed, _ := c.headLanded(head); !landed {
			return dagrun.ConversationHead{}, err
		}
	}
	return head.public(), nil
}

func (c *conversation) ReadFiles(ctx context.Context, fn func(dagrun.ConversationFile, io.Reader) error) (dagrun.ConversationHead, error) {
	head, files, err := c.openFiles(ctx)
	defer func() {
		for _, f := range files {
			_ = f.Close()
		}
	}()
	if err != nil {
		return dagrun.ConversationHead{}, err
	}
	for i, rec := range head.Files {
		if err := ctx.Err(); err != nil {
			return dagrun.ConversationHead{}, err
		}
		if err := fn(rec.public(), &exactReader{r: files[i], left: rec.Size}); err != nil {
			return dagrun.ConversationHead{}, err
		}
	}
	return head.public(), nil
}

// openFiles opens every file of the head under the lock, so that no turn
// kept meanwhile removes a file that the head names. The files stay readable
// once the lock is released. It returns the files it opened, also on error.
func (c *conversation) openFiles(ctx context.Context) (headRecord, []*os.File, error) {
	unlock, err := c.lock(ctx)
	if errors.Is(err, os.ErrNotExist) {
		return headRecord{}, nil, nil
	}
	if err != nil {
		return headRecord{}, nil, err
	}
	defer unlock()

	head, err := c.readHead()
	if err != nil {
		return headRecord{}, nil, err
	}
	files := make([]*os.File, 0, len(head.Files))
	for _, rec := range head.Files {
		f, err := fileutil.Open(c.filePath(rec.Turn, rec.Name))
		if err != nil {
			return headRecord{}, files, fmt.Errorf("open file %q of conversation %q: %w", rec.Name, c.name, err)
		}
		files = append(files, f)
	}
	return head, files, nil
}

func (c *conversation) KeepTurn(ctx context.Context, req dagrun.KeepTurnRequest) (dagrun.ConversationHead, error) {
	unlock, err := c.lockActive(ctx)
	if err != nil {
		return dagrun.ConversationHead{}, err
	}
	defer unlock()

	head, err := c.readHead()
	if err != nil {
		return dagrun.ConversationHead{}, err
	}
	if !head.isActive(req.TurnID) {
		if req.TurnID != "" && head.LastTurnID == req.TurnID {
			return head.public(), nil
		}
		return dagrun.ConversationHead{}, c.notActive(req.TurnID)
	}

	// A turn that writes files is one of a CLI, which must not settle the
	// mark of a prompt that an agent with its own session may have seen.
	if head.Session != nil && len(req.Files) > 0 {
		return dagrun.ConversationHead{}, fmt.Errorf("%w: conversation %q holds the session of an agent", dagrun.ErrConversationAgentKind, c.name)
	}
	w := &turnWriter{conv: c, number: head.Turns + 1, budget: c.maxSize, appended: make(map[string]int64)}
	// A turn of the same number that stopped before the head moved may
	// have left files in the directory of the number.
	if err := fileutil.RemoveAll(w.dir()); err != nil {
		return dagrun.ConversationHead{}, fmt.Errorf("clear files of conversation %q: %w", c.name, err)
	}

	turn := req.Turn
	turn.Number = w.number
	turn.TurnID = head.Active.ID
	turn.DAGRun = head.Active.DAGRun
	turn.AttemptID = head.Active.AttemptID
	turn.Step = head.Active.Step
	turn.StartedAt = head.Active.StartedAt

	next := head
	next.Turns = w.number
	next.LastTurnID = head.Active.ID
	next.Active = nil
	if next.Session != nil && !req.Uncertain {
		var msgID string
		var pushBack int
		if mark := next.Session.Prompt(head.Active.DAGRun, head.Active.Step); mark != nil {
			msgID, pushBack = mark.MessageID, mark.PushBack
		}
		updated := next.Session.WithoutPrompt(head.Active.DAGRun, head.Active.Step).WithReceipt(dagrun.TurnReceipt{
			DAGRun:    head.Active.DAGRun,
			Step:      head.Active.Step,
			MessageID: msgID,
			PushBack:  pushBack,
			TurnID:    head.Active.ID,
		})
		next.Session = &updated
	}
	next.Files, err = w.write(head.Files, req.Files)
	if err == nil {
		err = w.syncDir()
	}
	if err == nil {
		next.TurnsSize, err = c.appendTurn(head.TurnsSize, turn)
	}
	if err != nil {
		w.rollback()
		return dagrun.ConversationHead{}, err
	}
	if err := c.writeHead(next); err != nil {
		// The new head may be in place, its directory alone unsynced, and
		// then the turn is kept. The files of the previous head stay, in
		// case a crash brings that head back.
		landed, readErr := c.headLanded(next)
		if readErr != nil {
			return dagrun.ConversationHead{}, errors.Join(err, readErr)
		}
		if !landed {
			w.rollback()
			return dagrun.ConversationHead{}, err
		}
		return next.public(), nil
	}
	w.removeSuperseded()
	return next.public(), nil
}

// MarkPrompted implements dagrun.SessionConversation.
func (c *conversation) MarkPrompted(ctx context.Context, turnID, ref string, binding dagrun.SessionBinding, mark dagrun.PromptMark) error {
	unlock, err := c.lockActive(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	head, err := c.readHead()
	if err != nil {
		return err
	}
	if !head.isActive(turnID) {
		return c.notActive(turnID)
	}
	if len(head.Files) > 0 && head.Session == nil {
		return fmt.Errorf("%w: conversation %q holds the files of a CLI", dagrun.ErrConversationAgentKind, c.name)
	}
	session := dagrun.ConversationSession{Ref: ref, Binding: binding}
	if head.Session != nil {
		session.Prompts = head.Session.Prompts
		session.Receipts = head.Session.Receipts
	}
	mark.DAGRun, mark.Step = head.Active.DAGRun, head.Active.Step
	head.Session = new(session.WithPrompt(mark).WithoutReceipt(mark.DAGRun, mark.Step))
	// The mark must be on stable storage before the prompt goes out, so a
	// head that may not have landed fails the turn.
	return c.writeHead(head)
}

// AckTurnReceipt implements dagrun.SessionConversation.
func (c *conversation) AckTurnReceipt(ctx context.Context, dagRun ir.DAGRunRef, step, turnID string) error {
	unlock, err := c.lock(ctx)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock()

	head, err := c.readHead()
	if err != nil || head.Session == nil {
		return err
	}
	receipt := head.Session.Receipt(dagRun, step)
	if receipt == nil || (turnID != "" && receipt.TurnID != turnID) {
		return nil
	}
	head.Session = new(head.Session.WithoutReceipt(dagRun, step))
	if err := c.writeHead(head); err != nil {
		if cleared, readErr := c.receiptCleared(dagRun, step, turnID); readErr != nil || !cleared {
			return err
		}
	}
	return nil
}

func (c *conversation) ReleaseTurn(ctx context.Context, turnID string) error {
	unlock, err := c.lockActive(ctx)
	if err != nil {
		return err
	}
	defer unlock()

	head, err := c.readHead()
	if err != nil {
		return err
	}
	if !head.isActive(turnID) {
		return c.notActive(turnID)
	}
	head.Active = nil
	if err := c.writeHead(head); err != nil {
		// The new head may be in place, its directory alone unsynced, and
		// then the turn has ended.
		if landed, _ := c.headLanded(head); !landed {
			return err
		}
	}
	return nil
}

func (c *conversation) Turns(context.Context) ([]dagrun.ConversationTurn, error) {
	head, err := c.readHead()
	if err != nil || head.Turns == 0 {
		return nil, err
	}
	f, err := fileutil.Open(filepath.Join(c.dir, conversationTurnsFile))
	if err != nil {
		return nil, fmt.Errorf("open turns of conversation %q: %w", c.name, err)
	}
	defer func() { _ = f.Close() }()

	turns := make([]dagrun.ConversationTurn, 0, head.Turns)
	r := bufio.NewReader(&exactReader{r: f, left: head.TurnsSize})
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			var turn dagrun.ConversationTurn
			if err := json.Unmarshal(line, &turn); err != nil {
				return nil, fmt.Errorf("read turn %d of conversation %q: %w", len(turns)+1, c.name, err)
			}
			turns = append(turns, turn)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read turns of conversation %q: %w", c.name, err)
		}
	}
	if len(turns) != head.Turns {
		return nil, fmt.Errorf("conversation %q holds %d turns, its head %d", c.name, len(turns), head.Turns)
	}
	return turns, nil
}

// turnWriter writes the files of a turn and undoes the writes of a turn
// that keeps nothing.
type turnWriter struct {
	conv   *conversation
	number int
	// budget is what the conversation may still grow by.
	budget int64
	// appended holds the path of each file that the turn appended to, with
	// its length at the head.
	appended map[string]int64
	// superseded holds the files that the turn's whole files replace, to
	// remove once the turn is kept.
	superseded []string
	// wroteWhole tells whether the turn wrote a whole file.
	wroteWhole bool
}

// write writes updates and returns the files of the head that keeps them.
func (w *turnWriter) write(current []fileRecord, updates []dagrun.ConversationFileUpdate) ([]fileRecord, error) {
	files := make(map[string]fileRecord, len(current)+len(updates))
	for _, rec := range current {
		files[rec.Name] = rec
	}
	seen := make(map[string]bool, len(updates))
	for _, u := range updates {
		if !validConversationFileName(u.Name) {
			return nil, fmt.Errorf("invalid file name %q in conversation %q", u.Name, w.conv.name)
		}
		if seen[u.Name] {
			return nil, fmt.Errorf("file %q of conversation %q is kept twice", u.Name, w.conv.name)
		}
		seen[u.Name] = true

		rec, err := w.writeFile(files, u)
		if err != nil {
			return nil, err
		}
		files[u.Name] = rec
	}

	var total int64
	for _, rec := range files {
		total += rec.Size
	}
	if total > w.conv.maxSize {
		return nil, w.conv.tooLarge()
	}
	return slices.SortedFunc(maps.Values(files), func(a, b fileRecord) int {
		return strings.Compare(a.Name, b.Name)
	}), nil
}

// writeFile writes u and returns the file's record after it.
func (w *turnWriter) writeFile(files map[string]fileRecord, u dagrun.ConversationFileUpdate) (fileRecord, error) {
	old, exists := files[u.Name]
	if u.Append && !exists {
		return fileRecord{}, fmt.Errorf("file %q of conversation %q has no bytes to append to", u.Name, w.conv.name)
	}
	rec := fileRecord{Name: u.Name, Turn: w.number}
	h := sha256.New()
	if u.Append {
		// An appended file keeps its bytes at the head, which count
		// against the limit with the bytes that follow them.
		w.budget -= old.Size
		if w.budget < 0 {
			return fileRecord{}, w.conv.tooLarge()
		}
		rec = old
		if err := h.(encoding.BinaryUnmarshaler).UnmarshalBinary(old.HashState); err != nil {
			return fileRecord{}, fmt.Errorf("resume hash of file %q of conversation %q: %w", u.Name, w.conv.name, err)
		}
	} else if !w.wroteWhole {
		if err := w.mkdir(); err != nil {
			return fileRecord{}, err
		}
		w.wroteWhole = true
	}

	p := w.conv.filePath(rec.Turn, u.Name)
	f, err := fileutil.OpenOrCreateFileForRandomWrite(p)
	if err != nil {
		return fileRecord{}, err
	}
	if u.Append {
		w.appended[p] = old.Size
	}
	n, err := writeFileAt(f, rec.Size, h, u.Data, w.budget)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fileRecord{}, fmt.Errorf("write file %q of conversation %q: %w", u.Name, w.conv.name, err)
	}
	if n > w.budget {
		return fileRecord{}, w.conv.tooLarge()
	}
	w.budget -= n

	state, err := h.(encoding.BinaryMarshaler).MarshalBinary()
	if err != nil {
		return fileRecord{}, fmt.Errorf("save hash of file %q of conversation %q: %w", u.Name, w.conv.name, err)
	}
	if exists && !u.Append {
		w.superseded = append(w.superseded, w.conv.filePath(old.Turn, old.Name))
	}
	rec.Size += n
	rec.SHA256 = hex.EncodeToString(h.Sum(nil))
	rec.HashState = state
	return rec, nil
}

// dir is the directory of the turn's whole files.
func (w *turnWriter) dir() string {
	return filepath.Join(w.conv.dir, conversationFilesDir, strconv.Itoa(w.number))
}

// mkdir creates the directory of the turn's whole files, and files/ when it
// is missing, and puts their entries on stable storage. It creates nothing
// above the conversation's directory.
func (w *turnWriter) mkdir() error {
	for _, dir := range []string{filepath.Dir(w.dir()), w.dir()} {
		if err := w.conv.mkdir(dir); err != nil {
			return err
		}
		if err := fileutil.SyncDir(filepath.Dir(dir)); err != nil {
			return fmt.Errorf("sync files of conversation %q: %w", w.conv.name, err)
		}
	}
	return nil
}

// syncDir puts the entries of the turn's whole files on stable storage.
func (w *turnWriter) syncDir() error {
	if !w.wroteWhole {
		return nil
	}
	if err := fileutil.SyncDir(w.dir()); err != nil {
		return fmt.Errorf("sync files of conversation %q: %w", w.conv.name, err)
	}
	return nil
}

// rollback cuts the appended files back to the head and removes the whole
// files, which no head names.
func (w *turnWriter) rollback() {
	for p, size := range w.appended {
		_ = truncateFile(p, size)
	}
	_ = fileutil.RemoveAll(w.dir())
}

// removeSuperseded removes the files that the kept turn replaced, and
// their directories once empty. A file it cannot remove, such as one that a
// reader holds open on Windows, stays until the run is deleted.
func (w *turnWriter) removeSuperseded() {
	for _, p := range w.superseded {
		if fileutil.Remove(p) == nil {
			_ = fileutil.Remove(filepath.Dir(p))
		}
	}
}

// writeFileAt cuts f at offset and writes data after it, through h, up to
// one byte past limit, and syncs f. It returns the number of bytes written.
func writeFileAt(f *os.File, offset int64, h hash.Hash, data io.Reader, limit int64) (int64, error) {
	if err := f.Truncate(offset); err != nil {
		return 0, err
	}
	if limit < math.MaxInt64 {
		limit++
	}
	n, err := io.Copy(io.MultiWriter(io.NewOffsetWriter(f, offset), h), io.LimitReader(data, limit))
	if err != nil {
		return n, err
	}
	return n, fileutil.Sync(f)
}

// appendTurn writes turn's line after the first size bytes of turns.jsonl
// and returns the length of the file with it.
func (c *conversation) appendTurn(size int64, turn dagrun.ConversationTurn) (int64, error) {
	line, err := json.Marshal(turn)
	if err != nil {
		return 0, fmt.Errorf("encode turn of conversation %q: %w", c.name, err)
	}
	line = append(line, '\n')
	f, err := fileutil.OpenOrCreateFileForRandomWrite(filepath.Join(c.dir, conversationTurnsFile))
	if err != nil {
		return 0, err
	}
	defer func() { _ = f.Close() }()
	if err := f.Truncate(size); err != nil {
		return 0, err
	}
	if _, err := f.WriteAt(line, size); err != nil {
		return 0, fmt.Errorf("write turn of conversation %q: %w", c.name, err)
	}
	if err := fileutil.Sync(f); err != nil {
		return 0, err
	}
	if size == 0 {
		// The first turn may have created the file, whose entry reaches
		// stable storage before a head names it.
		if err := fileutil.SyncDir(c.dir); err != nil {
			return 0, fmt.Errorf("sync conversation %q: %w", c.name, err)
		}
	}
	return size + int64(len(line)), nil
}

func (c *conversation) readHead() (headRecord, error) {
	var head headRecord
	data, err := fileutil.ReadFile(filepath.Join(c.dir, conversationHeadFile))
	if errors.Is(err, os.ErrNotExist) {
		return head, nil
	}
	if err != nil {
		return head, fmt.Errorf("read head of conversation %q: %w", c.name, err)
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return head, fmt.Errorf("decode head of conversation %q: %w", c.name, err)
	}
	return head, nil
}

func (c *conversation) writeHead(head headRecord) error {
	data, err := json.Marshal(head)
	if err != nil {
		return fmt.Errorf("encode head of conversation %q: %w", c.name, err)
	}
	if err := fileutil.WriteFileAtomic(filepath.Join(c.dir, conversationHeadFile), data, conversationFileMode); err != nil {
		return fmt.Errorf("write head of conversation %q: %w", c.name, err)
	}
	return nil
}

// headLanded reports whether next is the head after a write of next failed,
// as when the new head is in place and only the sync of its directory
// failed. Under the lock, every write changes the kept turns or the active
// turn, so they tell next from the head it replaced.
func (c *conversation) headLanded(next headRecord) (bool, error) {
	now, err := c.readHead()
	if err != nil {
		return false, err
	}
	return now.Turns == next.Turns && now.activeID() == next.activeID(), nil
}

// receiptCleared reports whether the matching receipt for step in dagRun is
// no longer present in the persisted head after an AckTurnReceipt write error.
func (c *conversation) receiptCleared(dagRun ir.DAGRunRef, step, turnID string) (bool, error) {
	now, err := c.readHead()
	if err != nil {
		return false, err
	}
	if now.Session == nil {
		return true, nil
	}
	receipt := now.Session.Receipt(dagRun, step)
	return receipt == nil || (turnID != "" && receipt.TurnID != turnID), nil
}

// create creates the conversation's directory.
func (c *conversation) create() error {
	for _, dir := range []string{filepath.Dir(c.dir), c.dir} {
		if err := c.mkdir(dir); err != nil {
			return err
		}
	}
	return nil
}

// mkdir creates dir in its parent, which must exist. It fails once the
// run's directory is gone, so that a conversation opened before its run was
// deleted cannot bring the run's directory back.
func (c *conversation) mkdir(dir string) error {
	err := os.Mkdir(dir, conversationDirMode)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("%w: the run of conversation %q is gone", dagrun.ErrDAGRunIDNotFound, c.name)
	}
	if err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create conversation %q: %w", c.name, err)
	}
	return nil
}

// syncEntries puts the entries of the conversation's directory and of the
// directory of conversations on stable storage.
func (c *conversation) syncEntries() error {
	for _, dir := range []string{filepath.Dir(c.dir), c.runDir} {
		if err := fileutil.SyncDir(dir); err != nil {
			return fmt.Errorf("sync conversation %q: %w", c.name, err)
		}
	}
	return nil
}

// lock waits until ctx ends for the lock of the conversation and returns
// its release. The operating system releases it when the process exits. It
// fails with an error that wraps os.ErrNotExist while no turn has created
// the conversation.
func (c *conversation) lock(ctx context.Context) (func(), error) {
	p := filepath.Join(c.dir, conversationLockFile)
	for {
		l, err := fileutil.TryLockFile(ctx, p, conversationFileMode)
		if err == nil {
			return func() { _ = l.Unlock() }, nil
		}
		if !errors.Is(err, fileutil.ErrLocked) {
			return nil, fmt.Errorf("lock conversation %q: %w", c.name, err)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(conversationLockInterval):
		}
	}
}

// lockActive locks a conversation that a started turn has created.
func (c *conversation) lockActive(ctx context.Context) (func(), error) {
	unlock, err := c.lock(ctx)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("%w: conversation %q has no turn", dagrun.ErrTurnNotActive, c.name)
	}
	return unlock, err
}

func (c *conversation) notActive(turnID string) error {
	return fmt.Errorf("%w: turn %s of conversation %q", dagrun.ErrTurnNotActive, turnID, c.name)
}

func (c *conversation) tooLarge() error {
	return fmt.Errorf("%w: conversation %q would pass %d bytes", dagrun.ErrConversationTooLarge, c.name, c.maxSize)
}

// filePath returns where the file name that turn wrote whole is stored.
func (c *conversation) filePath(turn int, name string) string {
	sum := sha256.Sum256([]byte(name))
	return filepath.Join(c.dir, conversationFilesDir, strconv.Itoa(turn), hex.EncodeToString(sum[:])[:fileKeyLen])
}

// conversationKey returns the name of the directory of the conversation
// name: a readable form of name, and a hash that tells apart names that
// differ only in letter case.
func conversationKey(name string) string {
	sum := sha256.Sum256([]byte(name))
	return fileutil.SafeKey(name) + "-" + hex.EncodeToString(sum[:])[:conversationKeyHashLen]
}

func truncateFile(p string, size int64) error {
	f, err := fileutil.OpenOrCreateFileForRandomWrite(p)
	if err != nil {
		return err
	}
	return errors.Join(f.Truncate(size), f.Close())
}

// validConversationFileName reports whether name is a relative path that no
// host reads as one outside the conversation's files. Another host places
// the file by its name, and on Windows a backslash separates elements and a
// colon names a drive.
func validConversationFileName(name string) bool {
	return fs.ValidPath(name) && name != "." && !strings.ContainsAny(name, `\:`)
}

func (h headRecord) isActive(turnID string) bool {
	return h.Active != nil && h.Active.ID == turnID
}

// activeID returns the ID of the active turn, or "" when no turn is active.
func (h headRecord) activeID() string {
	if h.Active == nil {
		return ""
	}
	return h.Active.ID
}

func (h headRecord) public() dagrun.ConversationHead {
	head := dagrun.ConversationHead{Turns: h.Turns, LastTurnID: h.LastTurnID, Active: h.Active, Session: h.Session}
	for _, rec := range h.Files {
		head.Files = append(head.Files, rec.public())
	}
	return head
}

func (r fileRecord) public() dagrun.ConversationFile {
	return dagrun.ConversationFile{Name: r.Name, Size: r.Size, SHA256: r.SHA256}
}

// exactReader reads the first left bytes of r and fails when r ends before
// them.
type exactReader struct {
	r    io.Reader
	left int64
}

func (e *exactReader) Read(p []byte) (int, error) {
	if e.left <= 0 {
		return 0, io.EOF
	}
	if int64(len(p)) > e.left {
		p = p[:e.left]
	}
	n, err := e.r.Read(p)
	e.left -= int64(n)
	if errors.Is(err, io.EOF) && e.left > 0 {
		err = io.ErrUnexpectedEOF
	}
	if err == nil && e.left == 0 {
		err = io.EOF
	}
	return n, err
}
