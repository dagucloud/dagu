// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis/file/dagrun/statusfile"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testMaxSize is the compaction limit the tests set, so that records of a
// few KiB pass it as the records of a long run pass statusFileMaxSize.
const testMaxSize = 64 << 10

// A run that repeats a step without a limit appends a status for a long time.
// The file stays small and keeps the last record. Each status changes a field
// of a quarter of the limit, so each is a full record and the writes pass
// the limit again and again.
func TestAttempt_WriteBoundsFileSize(t *testing.T) {
	t.Parallel()

	dir := createTempDir(t)
	file := filepath.Join(dir, "status.dat")
	ctx := context.Background()

	att, err := NewAttempt(file, nil)
	require.NoError(t, err)
	att.maxSize = testMaxSize
	require.NoError(t, att.Open(ctx))
	defer func() { _ = att.Close(ctx) }()

	pad := strings.Repeat("x", testMaxSize/4)
	writes := 4 * testMaxSize / len(pad)
	var largest int64
	compactions := 0
	for i := 1; i <= writes; i++ {
		st := createTestStatus(ir.Running)
		st.PID = ir.PID(i)
		st.Nodes[0].Error = strconv.Itoa(i) + pad
		require.NoError(t, att.Write(ctx, st))
		if att.appended == 0 {
			compactions++
		}
		info, err := os.Stat(file)
		require.NoError(t, err)
		largest = max(largest, info.Size())
	}
	require.GreaterOrEqual(t, compactions, 3, "the writes pass the limit")
	assert.Less(t, largest, int64(testMaxSize+2*len(pad)))

	status, err := ParseStatusFile(file)
	require.NoError(t, err)
	assert.Equal(t, ir.PID(writes), status.PID)

	// The writer is still usable and the temporary files are gone.
	require.NoError(t, att.Write(ctx, createTestStatus(ir.Succeeded)))
	status, err = ParseStatusFile(file)
	require.NoError(t, err)
	assert.Equal(t, ir.Succeeded, status.Status)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.HasSuffix(e.Name(), ".tmp"), e.Name())
	}
}

// A reader that opens the file during the replacements finds a status, sees
// whole records, and never goes back to an older one.
func TestAttempt_CompactionKeepsReadersWhole(t *testing.T) {
	t.Parallel()

	dir := createTempDir(t)
	file := filepath.Join(dir, "status.dat")
	ctx := context.Background()

	att, err := NewAttempt(file, nil)
	require.NoError(t, err)
	att.maxSize = testMaxSize
	require.NoError(t, att.Open(ctx))
	defer func() { _ = att.Close(ctx) }()

	// Big records that each change make the file cross the limit often.
	pad := strings.Repeat("x", testMaxSize/4)
	writes := 10 * testMaxSize / len(pad)
	first := createTestStatus(ir.Running)
	first.PID = 0
	require.NoError(t, att.Write(ctx, first))

	var wg sync.WaitGroup
	stop := make(chan struct{})
	readErr := make(chan error, 1)
	wg.Go(func() {
		last := ir.PID(0)
		for {
			select {
			case <-stop:
				return
			default:
			}
			if !statusFileExists(file) {
				readErr <- errors.New("the status file holds no status")
				return
			}
			st, err := ParseStatusFile(file)
			if err != nil {
				readErr <- err
				return
			}
			if st.PID < last {
				readErr <- assert.AnError
				return
			}
			last = st.PID
		}
	})

	compactions := 0
	for i := 1; i <= writes; i++ {
		st := createTestStatus(ir.Running)
		st.PID = ir.PID(i)
		st.Nodes[0].Error = strconv.Itoa(i) + pad
		require.NoError(t, att.Write(ctx, st))
		if att.appended == 0 {
			compactions++
		}
	}
	close(stop)
	wg.Wait()

	select {
	case err := <-readErr:
		t.Fatalf("reader failed: %v", err)
	default:
	}
	assert.GreaterOrEqual(t, compactions, 5, "the writes pass the limit")
	info, err := os.Stat(file)
	require.NoError(t, err)
	assert.Less(t, info.Size(), int64(testMaxSize+4*len(pad)))
}

// Replacing a file is not atomic for readers on Windows: a read there can
// find the status file missing while a compaction renames its temporary file
// over it. The read looks again while that temporary file is there, and once
// more after it is gone, without waiting. Elsewhere the rename is atomic, and
// a missing file fails the read at once.
func TestStatusReadRetriesMissingFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	file := filepath.Join(dir, JSONLStatusFile)
	// read reports how often a read of file that finds no file the first
	// failures times is tried, and how it ends.
	read := func(failures int) (int, error) {
		tries := 0
		err := retryReplacedStatusRead(file, func() error {
			tries++
			if tries <= failures {
				return &os.PathError{Op: "open", Path: file, Err: os.ErrNotExist}
			}
			return nil
		})
		return tries, err
	}

	tries, err := read(1)
	if runtime.GOOS != "windows" {
		require.ErrorIs(t, err, os.ErrNotExist)
		assert.Equal(t, 1, tries)
		return
	}
	// A compaction that ended since the miss left the new file in place.
	require.NoError(t, err)
	tries, err = read(2)
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.Equal(t, 2, tries)

	// While the temporary file of a compaction is there, the read looks
	// again a few times.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "compact_1.tmp"), nil, 0o600))
	tries, err = read(statusMissingRetries)
	require.NoError(t, err)
	assert.Equal(t, statusMissingRetries+1, tries)
	tries, err = read(statusMissingRetries + 1)
	require.ErrorIs(t, err, os.ErrNotExist)
	assert.Equal(t, statusMissingRetries+1, tries)
}

// A record larger than the limit is not compacted at each write.
func TestAttempt_CompactionSkipsSingleBigRecord(t *testing.T) {
	t.Parallel()

	dir := createTempDir(t)
	file := filepath.Join(dir, "status.dat")
	ctx := context.Background()

	att, err := NewAttempt(file, nil)
	require.NoError(t, err)
	att.maxSize = testMaxSize
	require.NoError(t, att.Open(ctx))
	defer func() { _ = att.Close(ctx) }()

	big := createTestStatus(ir.Running)
	big.Nodes[0].Error = strings.Repeat("y", testMaxSize+1)
	require.NoError(t, att.Write(ctx, big))
	assert.Equal(t, 1, att.appended)
	require.NoError(t, att.Write(ctx, big))
	assert.Equal(t, 0, att.appended, "the second write compacts")
	require.NoError(t, att.Write(ctx, big))
	assert.Equal(t, 1, att.appended)
}

// A writer that could not open again after a compaction opens on the next
// write, so the later statuses of the run are still kept.
func TestAttempt_WriteReopensClosedWriter(t *testing.T) {
	t.Parallel()

	dir := createTempDir(t)
	file := filepath.Join(dir, "status.dat")
	ctx := context.Background()

	att, err := NewAttempt(file, nil)
	require.NoError(t, err)
	require.NoError(t, att.Open(ctx))
	defer func() { _ = att.Close(ctx) }()
	require.NoError(t, att.Write(ctx, createTestStatus(ir.Running)))

	// The state that a failed reopen leaves: the writer is set but closed.
	require.NoError(t, att.writer.close())

	require.NoError(t, att.Write(ctx, createTestStatus(ir.Succeeded)))
	status, err := ParseStatusFile(file)
	require.NoError(t, err)
	assert.Equal(t, ir.Succeeded, status.Status)
}

// Two attempts can hold the same status file open, as a compare-and-swap does
// beside the runner. A write after the other attempt compacted the file goes
// to the current file, so readers see it.
func TestAttempt_WriteFollowsCompactionByOtherAttempt(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("Windows cannot replace a file that another handle holds open, so no compaction happens")
	}
	dir := createTempDir(t)
	file := filepath.Join(dir, "status.dat")
	ctx := context.Background()

	runner, err := NewAttempt(file, nil)
	require.NoError(t, err)
	runner.maxSize = testMaxSize
	require.NoError(t, runner.Open(ctx))
	defer func() { _ = runner.Close(ctx) }()
	big := createTestStatus(ir.Running)
	big.Nodes[0].Error = strings.Repeat("y", testMaxSize+1)
	require.NoError(t, runner.Write(ctx, big))

	other, err := NewAttempt(file, nil)
	require.NoError(t, err)
	require.NoError(t, other.Open(ctx))
	defer func() { _ = other.Close(ctx) }()

	require.NoError(t, runner.Write(ctx, big))
	require.Equal(t, 0, runner.appended, "the runner compacts")
	require.NoError(t, other.Write(ctx, createTestStatus(ir.Succeeded)))
	status, err := ParseStatusFile(file)
	require.NoError(t, err)
	assert.Equal(t, ir.Succeeded, status.Status)
}

func TestRunningWriterCannotOverwriteRestoration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	file := filepath.Join(createTempDir(t), JSONLStatusFile)
	runner, err := NewAttempt(file, nil)
	require.NoError(t, err)
	require.NoError(t, runner.Open(ctx))
	t.Cleanup(func() { _ = runner.Close(ctx) })
	running := createTestStatus(ir.Running)
	require.NoError(t, runner.Write(ctx, running))

	other, err := NewAttempt(file, nil)
	require.NoError(t, err)
	require.NoError(t, other.Open(ctx))
	t.Cleanup(func() { _ = other.Close(ctx) })
	stopped := createTestStatus(ir.Failed)
	require.NoError(t, other.Write(ctx, stopped))
	require.ErrorIs(t, runner.Write(ctx, running), fileutil.ErrLocked)
	// An I/O failure drops the stale writer's descriptor before the operator
	// saves the restoration. Reopening onto the new file must not authorize it.
	runner.writer.mu.Lock()
	runner.writer.discardLocked()
	runner.writer.mu.Unlock()
	stopped.RestorationPending = true
	stopped.Nodes[0].Status = ir.NodeSucceeded
	stopped.Nodes[0].Restoration = &ir.StepRestoration{Reason: "verified"}
	require.NoError(t, other.Write(ctx, stopped))
	require.NoError(t, other.Close(ctx))
	for range 2 {
		require.ErrorIs(t, runner.Write(ctx, running), ErrWriteFailed)
	}
	// Closing the descriptor for compaction must not reset the fence either.
	require.NoError(t, runner.writer.close())
	require.ErrorIs(t, runner.Write(ctx, running), ErrWriteFailed)
	require.NoError(t, runner.Close(ctx))
	saved, err := ParseStatusFile(file)
	require.NoError(t, err)
	require.True(t, saved.RestorationPending)
	require.Equal(t, "verified", saved.Nodes[0].Restoration.Reason)
}

func TestCachedWriterAfterResume(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	file := filepath.Join(createTempDir(t), JSONLStatusFile)
	open := func() *Attempt {
		t.Helper()
		a, err := NewAttempt(file, nil)
		require.NoError(t, err)
		require.NoError(t, a.Open(ctx))
		t.Cleanup(func() { _ = a.Close(ctx) })
		return a
	}
	old := open()
	first := createTestStatus(ir.Running)
	first.QueuedAt = "first"
	require.NoError(t, old.Write(ctx, first))
	active := open()
	resumed := first
	resumed.QueuedAt, resumed.RestorationClaimDigest = "second", "new-claim"
	require.NoError(t, active.Write(ctx, resumed))
	require.ErrorIs(t, old.Write(ctx, first), ErrWriteFailed)
	resumed.Nodes[0].RetryCount++
	require.NoError(t, active.Write(ctx, resumed))
	saved, err := ParseStatusFile(file)
	require.NoError(t, err)
	require.Equal(t, resumed.RestorationClaimDigest, saved.RestorationClaimDigest)
	require.Equal(t, resumed.Nodes[0].RetryCount, saved.Nodes[0].RetryCount)
}

func TestAttempt_StaleSizeCompactionPreservesRestoration(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	file := filepath.Join(createTempDir(t), JSONLStatusFile)
	runner, err := NewAttempt(file, nil)
	require.NoError(t, err)
	require.NoError(t, runner.Open(ctx))
	t.Cleanup(func() { _ = runner.Close(ctx) })
	previous := createTestStatus(ir.Running)
	require.NoError(t, runner.Write(ctx, previous))

	// The runner pauses after appending, before compacting from memory.
	other, err := NewAttempt(file, nil)
	require.NoError(t, err)
	require.NoError(t, other.Open(ctx))
	restored := createTestStatus(ir.Failed)
	restored.RestorationPending = true
	restored.Nodes[0].Status = ir.NodeSucceeded
	restored.Nodes[0].Restoration = &ir.StepRestoration{Reason: "verified"}
	require.NoError(t, other.Write(ctx, restored))
	require.NoError(t, other.Close(ctx))

	runner.mu.Lock()
	err = runner.compactStatusLocked(ctx, &previous)
	runner.mu.Unlock()
	require.NoError(t, err)
	// A delayed terminal write from that execution must not follow
	// the replacement file and erase the restoration either.
	previous.Status = ir.Failed
	require.ErrorIs(t, runner.Write(ctx, previous), ErrWriteFailed)
	require.NoError(t, runner.Close(ctx))
	saved, err := ParseStatusFile(file)
	require.NoError(t, err)
	require.True(t, saved.RestorationPending)
	require.Equal(t, "verified", saved.Nodes[0].Restoration.Reason)
}

// A run that ends without closing its status file can leave it ending in change
// records. Reading rebuilds the newest status, and compaction leaves it as the
// one full record, which a second compaction does not replace.
func TestAttempt_CompactsChangeRecords(t *testing.T) {
	t.Parallel()

	file := filepath.Join(createTempDir(t), JSONLStatusFile)
	ctx := context.Background()

	st := createTestStatus(ir.Running)
	for i := range 10 {
		st.Nodes = append(st.Nodes, ir.NewNodeFromStep(ir.Step{Name: fmt.Sprintf("extra%d", i)}))
	}
	var enc statusfile.Encoder
	var data []byte
	for i := range 3 {
		st.Nodes[i].Status = ir.NodeSucceeded
		line, err := enc.Encode(st)
		require.NoError(t, err)
		data = append(append(data, line...), '\n')
	}
	require.Equal(t, 2, bytes.Count(data, []byte("\n~")), "the file must end in change records")
	require.NoError(t, os.WriteFile(file, data, 0600))

	att, err := NewAttempt(file, nil)
	require.NoError(t, err)
	read, err := att.ReadStatus(ctx)
	require.NoError(t, err)
	for i, node := range read.Nodes {
		assert.Equal(t, i < 3, node.Status == ir.NodeSucceeded, node.Step.Name)
	}

	require.NoError(t, att.Compact(ctx))
	compacted, err := fileutil.ReadFile(file)
	require.NoError(t, err)
	require.Equal(t, 1, bytes.Count(compacted, []byte("\n")))
	require.Equal(t, byte('{'), compacted[0])
	status, err := ParseStatusFile(file)
	require.NoError(t, err)
	assert.Equal(t, read, status)

	before, err := os.Stat(file)
	require.NoError(t, err)
	require.NoError(t, att.Compact(ctx))
	after, err := os.Stat(file)
	require.NoError(t, err)
	assert.True(t, os.SameFile(before, after), "a compacted file is not replaced")
}

// Compaction drops a cut-off line that follows the only record.
func TestAttempt_CompactDropsCutOffLine(t *testing.T) {
	t.Parallel()

	file := filepath.Join(createTempDir(t), JSONLStatusFile)
	ctx := context.Background()

	att, err := NewAttempt(file, nil)
	require.NoError(t, err)
	require.NoError(t, att.Open(ctx))
	require.NoError(t, att.Write(ctx, createTestStatus(ir.Succeeded)))
	require.NoError(t, att.Close(ctx))
	record, err := fileutil.ReadFile(file)
	require.NoError(t, err)

	require.NoError(t, os.WriteFile(file, append(record, `{"partial`...), 0600))
	require.NoError(t, att.Compact(ctx))
	compacted, err := fileutil.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, 1, bytes.Count(compacted, []byte("\n")))
	assert.NotContains(t, string(compacted), "partial")
	status, err := ParseStatusFile(file)
	require.NoError(t, err)
	assert.Equal(t, ir.Succeeded, status.Status)
}
