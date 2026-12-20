// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const testConversationRunID = "run-1"

func TestConversationKeep(t *testing.T) {
	_, conv := setupConversation(t, 1<<20)

	keepTurn(t, conv, whole("s.jsonl", "one\n"), whole("s/tool.txt", "result"))
	assert.Equal(t, map[string]string{"s.jsonl": "one\n", "s/tool.txt": "result"}, readConversation(t, conv))

	// The second turn appends to one file and rewrites the other.
	head := keepTurn(t, conv, appended("s.jsonl", "two\n"), whole("s/tool.txt", "new"))
	assert.Equal(t, 2, head.Turns)
	assert.Nil(t, head.Active)
	assert.Equal(t, map[string]string{"s.jsonl": "one\ntwo\n", "s/tool.txt": "new"}, readConversation(t, conv))

	turns, err := conv.Turns(context.Background())
	require.NoError(t, err)
	require.Len(t, turns, 2)
	assert.Equal(t, 1, turns[0].Number)
	assert.Equal(t, 2, turns[1].Number)
	assert.Equal(t, "reply 2", turns[1].Reply)
	// The step that ran the turn is the one that started it.
	assert.Equal(t, "chat", turns[1].Step)
	assert.Equal(t, "attempt-1", turns[1].AttemptID)
	assert.Equal(t, ir.NewDAGRunRef("test_DAG", testConversationRunID), turns[1].DAGRun)
}

// Turns started at once, each through its own handle as separate processes
// would, run one at a time.
func TestConversationStartRace(t *testing.T) {
	th, _ := setupConversation(t, 1<<20)
	store := NewConversationStore(th.Backend, 1<<20)

	const starters = 8
	errs := make(chan error, starters)
	ready := make(chan struct{})
	var wg sync.WaitGroup
	for range starters {
		conv, err := store.Open(th.Context, ir.NewDAGRunRef("test_DAG", testConversationRunID), "main")
		require.NoError(t, err)
		wg.Go(func() {
			<-ready
			_, err := conv.StartTurn(th.Context, dagrun.StartTurnRequest{Step: "chat"})
			errs <- err
		})
	}
	close(ready)
	wg.Wait()
	close(errs)

	started := 0
	for err := range errs {
		if err == nil {
			started++
			continue
		}
		require.ErrorIs(t, err, dagrun.ErrConversationBusy)
	}
	assert.Equal(t, 1, started)
}

// A turn whose files are refused keeps nothing, also of the files before the
// refused one, and stays active.
func TestConversationRefusedFiles(t *testing.T) {
	for name, updates := range map[string]func() []dagrun.ConversationFileUpdate{
		"ParentDir":     func() []dagrun.ConversationFileUpdate { return files(whole("../x", "x")) },
		"Absolute":      func() []dagrun.ConversationFileUpdate { return files(whole("/x", "x")) },
		"EmptyElement":  func() []dagrun.ConversationFileUpdate { return files(whole("a//b", "x")) },
		"Dot":           func() []dagrun.ConversationFileUpdate { return files(whole(".", "x")) },
		"Backslash":     func() []dagrun.ConversationFileUpdate { return files(whole(`..\x`, "x")) },
		"Colon":         func() []dagrun.ConversationFileUpdate { return files(whole("C:x", "x")) },
		"KeptTwice":     func() []dagrun.ConversationFileUpdate { return files(whole("t", "1"), whole("t", "2")) },
		"AppendMissing": func() []dagrun.ConversationFileUpdate { return files(appended("missing", "x")) },
		"LaterRefused": func() []dagrun.ConversationFileUpdate {
			return files(appended("s.jsonl", "lost\n"), whole("new.txt", "lost"), whole("../x", "x"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			_, conv := setupConversation(t, 1<<20)
			keepTurn(t, conv, whole("s.jsonl", "one\n"))
			head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
			require.NoError(t, err)

			_, err = conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: head.Active.ID, Files: updates()})
			require.Error(t, err)

			after, err := conv.Head(ctx)
			require.NoError(t, err)
			assert.Equal(t, 1, after.Turns)
			assert.Equal(t, head.Active, after.Active)
			assert.Equal(t, map[string]string{"s.jsonl": "one\n"}, readConversation(t, conv))

			_, err = conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: head.Active.ID, Files: files(appended("s.jsonl", "two\n"))})
			require.NoError(t, err)
			assert.Equal(t, map[string]string{"s.jsonl": "one\ntwo\n"}, readConversation(t, conv))
		})
	}
}

// A head write whose rename lands and whose directory sync then fails has
// moved the head all the same: the start, the keep, and the release succeed,
// and the turns they end are no longer active.
func TestConversationHeadSyncFails(t *testing.T) {
	ctx := context.Background()
	_, conv := setupConversation(t, 1<<20)
	keepTurn(t, conv, whole("s.jsonl", "one\n"))

	// Once a turn is kept, a turn that only appends syncs the conversation's
	// directory for its head writes alone.
	dir := conv.(*conversation).dir
	fileutil.OnSyncDirForTest(t, func(path string) error {
		if path == dir {
			return errors.New("sync failed")
		}
		return nil
	})

	head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
	require.NoError(t, err)
	require.NotNil(t, head.Active)

	kept, err := conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: head.Active.ID, Files: files(appended("s.jsonl", "two\n"))})
	require.NoError(t, err)
	assert.Equal(t, 2, kept.Turns)
	assert.Nil(t, kept.Active)
	require.ErrorIs(t, conv.ReleaseTurn(ctx, head.Active.ID), dagrun.ErrTurnNotActive)
	assert.Equal(t, map[string]string{"s.jsonl": "one\ntwo\n"}, readConversation(t, conv))

	released, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
	require.NoError(t, err)
	require.NoError(t, conv.ReleaseTurn(ctx, released.Active.ID))
	after, err := conv.Head(ctx)
	require.NoError(t, err)
	assert.Equal(t, 2, after.Turns)
	assert.Nil(t, after.Active)
}

// A head write that fails before its rename leaves the head as it was: the
// start and the release fail and change nothing.
func TestConversationHeadWriteFails(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory that refuses new files to its owner")
	}
	ctx := context.Background()
	_, conv := setupConversation(t, 1<<20)
	keepTurn(t, conv, whole("s.jsonl", "one\n"))
	active, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
	require.NoError(t, err)

	// The new head is written to a new file in the conversation's directory
	// before it replaces head.json.
	dir := conv.(*conversation).dir
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	gone := func(context.Context, dagrun.ActiveTurn) (bool, error) { return true, nil }
	_, err = conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat", Stale: gone})
	require.Error(t, err)
	require.Error(t, conv.ReleaseTurn(ctx, active.Active.ID))

	after, err := conv.Head(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, after.Turns)
	assert.Equal(t, active.Active, after.Active)
}

func TestConversationBusy(t *testing.T) {
	ctx := context.Background()
	_, conv := setupConversation(t, 1<<20)

	first, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{AttemptID: "a1", Step: "chat"})
	require.NoError(t, err)

	running := func(context.Context, dagrun.ActiveTurn) (bool, error) { return false, nil }
	_, err = conv.StartTurn(ctx, dagrun.StartTurnRequest{AttemptID: "a1", Step: "chat", Stale: running})
	require.ErrorIs(t, err, dagrun.ErrConversationBusy)
	assert.Contains(t, err.Error(), `"main"`)

	// A turn whose attempt is gone is replaced, and keeping it fails.
	var seen dagrun.ActiveTurn
	gone := func(_ context.Context, active dagrun.ActiveTurn) (bool, error) {
		seen = active
		return true, nil
	}
	second, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{AttemptID: "a2", Step: "chat", Stale: gone})
	require.NoError(t, err)
	assert.Equal(t, "a1", seen.AttemptID)
	assert.Equal(t, "a2", second.Active.AttemptID)

	_, err = conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: first.Active.ID, Files: []dagrun.ConversationFileUpdate{whole("s.jsonl", "lost")}})
	require.ErrorIs(t, err, dagrun.ErrTurnNotActive)

	_, err = conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: second.Active.ID, Files: []dagrun.ConversationFileUpdate{whole("s.jsonl", "kept")}})
	require.NoError(t, err)
	assert.Equal(t, map[string]string{"s.jsonl": "kept"}, readConversation(t, conv))
	turns, err := conv.Turns(ctx)
	require.NoError(t, err)
	require.Len(t, turns, 1)
	assert.Equal(t, second.Active.ID, turns[0].TurnID)
}

func TestConversationRelease(t *testing.T) {
	ctx := context.Background()
	_, conv := setupConversation(t, 1<<20)
	keepTurn(t, conv, whole("s.jsonl", "one\n"))

	head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
	require.NoError(t, err)
	require.NoError(t, conv.ReleaseTurn(ctx, head.Active.ID))

	_, err = conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: head.Active.ID, Files: []dagrun.ConversationFileUpdate{appended("s.jsonl", "two\n")}})
	require.ErrorIs(t, err, dagrun.ErrTurnNotActive)
	require.ErrorIs(t, conv.ReleaseTurn(ctx, head.Active.ID), dagrun.ErrTurnNotActive)

	after, err := conv.Head(ctx)
	require.NoError(t, err)
	assert.Equal(t, 1, after.Turns)
	assert.Nil(t, after.Active)
	assert.Equal(t, map[string]string{"s.jsonl": "one\n"}, readConversation(t, conv))
}

// A turn that wrote its bytes but never moved the head, as when its host
// stopped, leaves bytes past the head and files of its number. Readers and
// the next turn ignore them.
func TestConversationCutsAtHead(t *testing.T) {
	ctx := context.Background()
	_, conv := setupConversation(t, 1<<20)
	keepTurn(t, conv, whole("s.jsonl", "one\n"))

	stored := conv.(*conversation)
	appendRaw(t, stored.filePath(1, "s.jsonl"), "lost\n")
	appendRaw(t, filepath.Join(stored.dir, conversationTurnsFile), `{"number":2,"reply":"lost"}`+"\n")
	// A directory where the next turn stores a file blocks it unless the
	// turn clears what a stopped turn of its number left.
	require.NoError(t, os.MkdirAll(stored.filePath(2, "t.txt"), 0o700))

	assert.Equal(t, map[string]string{"s.jsonl": "one\n"}, readConversation(t, conv))
	turns, err := conv.Turns(ctx)
	require.NoError(t, err)
	require.Len(t, turns, 1)

	keepTurn(t, conv, appended("s.jsonl", "two\n"), whole("t.txt", "new"))
	assert.Equal(t, map[string]string{"s.jsonl": "one\ntwo\n", "t.txt": "new"}, readConversation(t, conv))
	turns, err = conv.Turns(ctx)
	require.NoError(t, err)
	require.Len(t, turns, 2)
	assert.Equal(t, "reply 2", turns[1].Reply)
}

func TestConversationMaxSize(t *testing.T) {
	ctx := context.Background()
	_, conv := setupConversation(t, 10)
	keepTurn(t, conv, whole("s.jsonl", "123456"))

	for name, update := range map[string]dagrun.ConversationFileUpdate{
		"Append":  appended("s.jsonl", "78901"),
		"Whole":   whole("s.jsonl", "12345678901"),
		"NewFile": whole("t.txt", "78901"),
	} {
		t.Run(name, func(t *testing.T) {
			head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, conv.ReleaseTurn(ctx, head.Active.ID)) })

			_, err = conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: head.Active.ID, Files: []dagrun.ConversationFileUpdate{update}})
			require.ErrorIs(t, err, dagrun.ErrConversationTooLarge)
			assert.Contains(t, err.Error(), "10 bytes")

			after, err := conv.Head(ctx)
			require.NoError(t, err)
			assert.Equal(t, 1, after.Turns)
			assert.Equal(t, head.Active, after.Active)
			assert.Equal(t, map[string]string{"s.jsonl": "123456"}, readConversation(t, conv))
		})
	}
}

func TestConversationDeletedWithRun(t *testing.T) {
	for name, remove := range map[string]func(RepositoryTest) error{
		"Retention": func(th RepositoryTest) error {
			_, err := th.Repository.RemoveOldDAGRuns(th.Context, "test_DAG", 0, persis.DAGRunRetentionOptions{})
			return err
		},
		"ByHand": func(th RepositoryTest) error {
			return th.Repository.RemoveDAGRun(th.Context, ir.NewDAGRunRef("test_DAG", testConversationRunID), persis.DAGRunRemoveOptions{})
		},
	} {
		t.Run(name, func(t *testing.T) {
			th, conv := setupConversation(t, 1<<20)
			keepTurn(t, conv, whole("s.jsonl", "one\n"))
			require.NotEmpty(t, conversationPaths(t, th.TmpDir))

			require.NoError(t, remove(th))

			assert.Empty(t, conversationPaths(t, th.TmpDir))
			_, err := NewConversationStore(th.Backend, 1<<20).Open(th.Context, ir.NewDAGRunRef("test_DAG", testConversationRunID), "main")
			require.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)

			// A conversation opened before the run was deleted stays gone.
			_, err = conv.StartTurn(th.Context, dagrun.StartTurnRequest{Step: "chat"})
			require.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
			assert.Empty(t, conversationPaths(t, th.TmpDir))
		})
	}
}

// A run deleted while a turn is kept stays deleted: the keep fails and
// creates none of the run's directories again.
func TestConversationDeletedDuringKeep(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows refuses to delete a run whose conversation files are open")
	}
	ctx := context.Background()
	th, conv := setupConversation(t, 1<<20)
	keepTurn(t, conv, whole("s.jsonl", "one\n"))
	head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{Step: "chat"})
	require.NoError(t, err)

	removeRun := func() {
		require.NoError(t, th.Repository.RemoveDAGRun(th.Context, ir.NewDAGRunRef("test_DAG", testConversationRunID), persis.DAGRunRemoveOptions{}))
	}
	_, err = conv.KeepTurn(ctx, dagrun.KeepTurnRequest{TurnID: head.Active.ID, Files: files(
		dagrun.ConversationFileUpdate{Name: "s.jsonl", Append: true, Data: &readHook{r: strings.NewReader("two\n"), before: removeRun}},
		whole("t.txt", "new"),
	)})
	require.ErrorIs(t, err, dagrun.ErrDAGRunIDNotFound)
	assert.Empty(t, conversationPaths(t, th.TmpDir))
}

// Names that differ only in letter case name different conversations and
// files, also where the file system ignores case.
func TestConversationCaseNames(t *testing.T) {
	th, lower := setupConversation(t, 1<<20)
	upper, err := NewConversationStore(th.Backend, 1<<20).Open(th.Context, ir.NewDAGRunRef("test_DAG", testConversationRunID), "MAIN")
	require.NoError(t, err)

	keepTurn(t, lower, whole("a", "1"), whole("A", "22"))
	keepTurn(t, upper, whole("a", "333"))

	assert.Equal(t, map[string]string{"a": "1", "A": "22"}, readConversation(t, lower))
	assert.Equal(t, map[string]string{"a": "333"}, readConversation(t, upper))
}

// The largest limit leaves no room for the byte past it that tells a file
// too large, and still keeps a file whole.
func TestConversationLargestLimit(t *testing.T) {
	_, conv := setupConversation(t, math.MaxInt64)
	keepTurn(t, conv, whole("s.jsonl", "one\n"))
	assert.Equal(t, map[string]string{"s.jsonl": "one\n"}, readConversation(t, conv))
}

// setupConversation returns the conversation "main" of a finished run, in a
// store whose conversations hold at most maxSize bytes.
func setupConversation(t *testing.T, maxSize int64) (RepositoryTest, dagrun.Conversation) {
	t.Helper()
	th := setupTestRepository(t)
	th.CreateAttempt(t, time.Date(2021, 1, 1, 0, 0, 0, 0, time.UTC), testConversationRunID, ir.Succeeded)
	conv, err := NewConversationStore(th.Backend, maxSize).Open(th.Context, ir.NewDAGRunRef("test_DAG", testConversationRunID), "main")
	require.NoError(t, err)
	return th, conv
}

// keepTurn runs a turn that keeps updates and returns the head after it.
func keepTurn(t *testing.T, conv dagrun.Conversation, updates ...dagrun.ConversationFileUpdate) dagrun.ConversationHead {
	t.Helper()
	ctx := context.Background()
	head, err := conv.StartTurn(ctx, dagrun.StartTurnRequest{
		DAGRun:    ir.NewDAGRunRef("test_DAG", testConversationRunID),
		AttemptID: "attempt-1",
		Step:      "chat",
	})
	require.NoError(t, err)
	number := head.Turns + 1
	kept, err := conv.KeepTurn(ctx, dagrun.KeepTurnRequest{
		TurnID: head.Active.ID,
		Files:  updates,
		Turn:   dagrun.ConversationTurn{Prompt: "prompt", Reply: "reply " + strconv.Itoa(number)},
	})
	require.NoError(t, err)
	return kept
}

// readConversation returns the content of each file at the head, checking
// it against the head's size and hash.
func readConversation(t *testing.T, conv dagrun.Conversation) map[string]string {
	t.Helper()
	files := make(map[string]string)
	_, err := conv.ReadFiles(context.Background(), func(file dagrun.ConversationFile, r io.Reader) error {
		data, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		assert.Equal(t, file.Size, int64(len(data)), file.Name)
		assert.Equal(t, hex.EncodeToString(sum[:]), file.SHA256, file.Name)
		files[file.Name] = string(data)
		return nil
	})
	require.NoError(t, err)
	return files
}

func files(updates ...dagrun.ConversationFileUpdate) []dagrun.ConversationFileUpdate {
	return updates
}

func whole(name, data string) dagrun.ConversationFileUpdate {
	return dagrun.ConversationFileUpdate{Name: name, Data: strings.NewReader(data)}
}

func appended(name, data string) dagrun.ConversationFileUpdate {
	return dagrun.ConversationFileUpdate{Name: name, Append: true, Data: strings.NewReader(data)}
}

// readHook reads r and calls before once, ahead of the first read.
type readHook struct {
	r      io.Reader
	before func()
}

func (h *readHook) Read(p []byte) (int, error) {
	if h.before != nil {
		h.before()
		h.before = nil
	}
	return h.r.Read(p)
}

func appendRaw(t *testing.T, path, data string) {
	t.Helper()
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	require.NoError(t, err)
	_, err = f.WriteString(data)
	require.NoError(t, errors.Join(err, f.Close()))
}

// conversationPaths returns the paths under dir that belong to a
// conversation.
func conversationPaths(t *testing.T, dir string) []string {
	t.Helper()
	var paths []string
	require.NoError(t, filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.Contains(filepath.ToSlash(path), "/"+conversationsDir+"/") {
			paths = append(paths, path)
		}
		return nil
	}))
	return paths
}

// The conversations of a root DAG-run open from the directory of an attempt
// of the root DAG-run or of its child, with no lookup of the run.
func TestConversationOfAttempt(t *testing.T) {
	t.Parallel()
	th, conv := setupConversation(t, 1<<20)
	keepTurn(t, conv, whole("a.jsonl", "turn 1\n"))
	root := ir.NewDAGRunRef("test_DAG", testConversationRunID)
	child, err := th.Backend.CreateAttempt(th.Context, persis.DAGRunCreateAttemptRequest{
		DAG: th.DAG("child_DAG").DAG, RootDAGRun: root, Timestamp: time.Now(), DAGRunID: "child-run",
	})
	require.NoError(t, err)
	rootAttempt, err := th.Backend.FindAttempt(th.Context, root)
	require.NoError(t, err)

	store := NewConversationStore(th.Backend, 1<<20)
	for name, attempt := range map[string]dagrun.Attempt{"root": rootAttempt, "child": child} {
		conversations, err := store.Of(dagrun.AttemptDir(attempt))
		require.NoError(t, err, name)
		opened, err := conversations.Open(th.Context, "main")
		require.NoError(t, err, name)
		assert.Equal(t, map[string]string{"a.jsonl": "turn 1\n"}, readConversation(t, opened), name)
	}
	_, err = store.Of(t.TempDir())
	assert.Error(t, err, "a directory of no run")
}
