// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis/file/dagrun/statusfile"
)

var (
	ErrWriterNotOpen = errors.New("writer is not open")
)

type Writer struct {
	target     string
	buffer     *bufio.Writer
	encoder    statusfile.Encoder
	file       *os.File
	mu         sync.Mutex
	bufferSize int

	// end is the size of the open file after this writer's last write, not
	// counting what the buffer holds. A larger file means that another writer
	// appended since.
	end int64
	// A replacement descriptor's size says nothing about which execution
	// wrote the file while the old descriptor was unavailable.
	recheck bool
}

// WriterOption defines functional options for configuring a Writer.
type WriterOption func(*Writer)

// NewWriter creates a new Writer instance for the specified target file path.
func NewWriter(target string, opts ...WriterOption) *Writer {
	w := &Writer{
		target:     target,
		bufferSize: 4096,
	}

	for _, opt := range opts {
		opt(w)
	}

	return w
}

// Open prepares the writer for writing by creating necessary directories
// and opening the target file.
func (w *Writer) Open() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.isOpenLocked() {
		return nil
	}

	dir := filepath.Dir(w.target)
	if err := fileutil.MkdirAllDurable(dir, 0750); err != nil {
		return fmt.Errorf("failed to create directory %s: %w", dir, err)
	}

	existed := fileutil.FileExists(w.target)
	file, err := fileutil.OpenOrCreateFile(w.target)
	if err != nil {
		return fmt.Errorf("failed to open file %s: %w", w.target, err)
	}
	if !existed {
		if err := fileutil.SyncDir(dir); err != nil {
			_ = file.Close()
			return fmt.Errorf("failed to sync directory %s: %w", dir, err)
		}
	}

	w.file = file
	w.buffer = bufio.NewWriterSize(file, w.bufferSize)
	w.end = sizeOf(file)
	// A change record must build on a line of the file it is appended to.
	w.encoder.Reset()
	w.endPartialLineLocked()
	return nil
}

// sizeOf returns the size of the open file, or -1 when it cannot be read, so
// that the next write checks how the file ends.
func sizeOf(file *os.File) int64 {
	info, err := file.Stat()
	if err != nil {
		return -1
	}
	return info.Size()
}

// endPartialLineLocked starts the next record on a line of its own when the
// file ends in a partial line, as a write cut off by a crash or a full disk
// leaves it. A record appended to that line would join it, and neither could
// be read. The newline goes out with the next record.
func (w *Writer) endPartialLineLocked() {
	if endsMidLine(w.target) {
		_ = w.buffer.WriteByte('\n')
	}
}

// endsMidLine reports whether the file ends in a partial line. A file that
// cannot be read is taken to, since an extra newline only adds an empty line,
// which readers skip.
func endsMidLine(path string) bool {
	file, err := fileutil.Open(path)
	if err != nil {
		return true
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return true
	}
	if info.Size() == 0 {
		return false
	}
	last := make([]byte, 1)
	if _, err := file.ReadAt(last, info.Size()-1); err != nil {
		return true
	}
	return last[0] != '\n'
}

// atCurrentEnd reports whether the last append still ends the file at target.
func (w *Writer) atCurrentEnd() bool {
	w.mu.Lock()
	defer w.mu.Unlock()

	open, err := w.file.Stat()
	if err != nil {
		return false
	}
	current, err := os.Stat(w.target)
	return err == nil && os.SameFile(open, current) && current.Size() == w.end
}

// prepareAppend readies the open file for the next record. It opens the target
// again when the path names another file than the open one, as after another
// writer of the same file compacted it, or when the open file can no longer be
// read, as an NFS handle goes stale when another host replaces the file.
// Appends to such a file would reach no reader. A usable open file is kept
// when the path cannot be read. When another writer appended to the open file,
// it may have left a partial line, which the next record must not join.
func (w *Writer) prepareAppend(ctx context.Context, incoming *ir.DAGRunStatus) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.isOpenLocked() {
		return nil
	}
	open, openErr := w.file.Stat()
	current, err := os.Stat(w.target)
	same := openErr == nil && err == nil && os.SameFile(open, current)
	if w.recheck && err != nil {
		return err
	}
	if err == nil && current.Size() > 0 && (w.recheck || !same || current.Size() != w.end) {
		// A stale execution can still have the file open when another
		// writer repairs it to Failed and an operator restores that stop.
		// Do not follow that replacement, even on a repeated write.
		latest, readErr := readLatestStatus(ctx, w.target)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return readErr
		}
		if saved := latest.Status; saved != nil && (saved.RestorationPending ||
			saved.QueuedAt != incoming.QueuedAt || (saved.Status.IsTerminal() && !incoming.Status.IsTerminal())) {
			return errors.New("status writer superseded by a newer checkpoint")
		}
	}
	w.recheck = false
	if same || (openErr == nil && err != nil) {
		if open.Size() != w.end {
			w.endPartialLineLocked()
			w.end = open.Size()
		}
		return nil
	}
	file, err := fileutil.OpenOrCreateFile(w.target)
	if err != nil {
		return fmt.Errorf("failed to open file %s: %w", w.target, err)
	}
	// Each write flushes, so the buffer holds nothing for the replaced file.
	_ = w.file.Close()
	w.file = file
	w.buffer.Reset(file)
	w.end = sizeOf(file)
	w.encoder.Reset()
	w.endPartialLineLocked()
	return nil
}

// Write appends a line that records the status to the file and syncs it.
func (w *Writer) Write(ctx context.Context, st ir.DAGRunStatus) error {
	if err := w.write(st); err != nil {
		logger.Error(ctx, "Failed to write status", tag.Error(err))
		return err
	}

	return nil
}

// write encodes a single status entry and persists it to disk.
func (w *Writer) write(st ir.DAGRunStatus) error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.isOpenLocked() {
		return ErrWriterNotOpen
	}

	line, err := w.encoder.Encode(st)
	if err != nil {
		return fmt.Errorf("failed to encode status: %w", err)
	}
	written := w.buffer.Buffered() + len(line) + 1
	if _, err := w.buffer.Write(append(line, '\n')); err != nil {
		w.discardLocked()
		return fmt.Errorf("failed to write status: %w", err)
	}
	if err := w.flushAndSyncLocked(); err != nil {
		w.discardLocked()
		return err
	}
	w.end += int64(written)
	return nil
}

// discardLocked closes the file after a failed write and drops what the write
// left in the buffer. A buffer that failed to write keeps failing, so the file
// must be opened again before the next write.
func (w *Writer) discardLocked() {
	w.recheck = true
	_ = w.file.Close()
	w.file = nil
	w.buffer = nil
}

// Close flushes any buffered data and closes the underlying file.
// It's safe to call close multiple times.
func (w *Writer) Close(ctx context.Context) error {
	if err := w.close(); err != nil {
		logger.Error(ctx, "Failed to close writer", tag.Error(err))
		return err
	}

	return nil
}

// close flushes any buffered data and closes the underlying file.
func (w *Writer) close() error {
	w.mu.Lock()
	defer w.mu.Unlock()

	if !w.isOpenLocked() {
		return nil
	}

	var errs []error

	if err := w.flushAndSyncLocked(); err != nil {
		errs = append(errs, err)
	}

	if err := w.file.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close error: %w", err))
	}

	// A compaction can also leave this writer closed if reopening fails.
	w.recheck = true
	w.file = nil
	w.buffer = nil

	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	return nil
}

// flushAndSyncLocked flushes the buffered output and syncs the file.
func (w *Writer) flushAndSyncLocked() error {
	var errs []error

	if err := w.buffer.Flush(); err != nil {
		errs = append(errs, fmt.Errorf("flush error: %w", err))
	}

	if err := fileutil.Sync(w.file); err != nil {
		errs = append(errs, fmt.Errorf("sync error: %w", err))
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	return nil
}

// IsOpen returns true if the writer is currently open.
func (w *Writer) IsOpen() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.isOpenLocked()
}

// isOpenLocked reports whether the writer has an open file.
func (w *Writer) isOpenLocked() bool {
	return w.file != nil && w.buffer != nil
}
