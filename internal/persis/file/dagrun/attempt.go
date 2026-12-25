// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/dagucloud/dagu/v2/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis/file/artifact"
	"github.com/dagucloud/dagu/v2/internal/persis/file/dagrun/statusfile"
	"github.com/dagucloud/dagu/v2/internal/persis/file/runpath"
)

// Error definitions for common issues
var (
	ErrStatusFileOpen    = errors.New("status file already open")
	ErrStatusFileNotOpen = errors.New("status file not open")
	ErrReadFailed        = errors.New("failed to read status file")
	ErrWriteFailed       = errors.New("failed to write to status file")
	ErrCompactFailed     = errors.New("failed to compact status file")
	ErrContextCanceled   = errors.New("operation canceled by context")
)

// statusFileMaxSize is the size above which the status file of a run that is
// still open is replaced with a file that holds only the last record.
const statusFileMaxSize = 1 << 20

// compactTempPattern names the temporary file that a compaction writes and
// then renames over the status file.
const compactTempPattern = "compact_*.tmp"

// statusMissingRetries bounds how often a status read on Windows looks again
// for a status file that a compaction is replacing.
const statusMissingRetries = 4

// DAGDefinition is the name of the file where the DAG definition is stored.
const DAGDefinition = "dag.json"

// OutputsFile is the name of the file where collected step outputs are stored.
const OutputsFile = "outputs.json"

// MessagesDir is the directory where per-step LLM messages are stored.
const MessagesDir = "messages"

// shortenedMessagesName matches the file name that stepMessagesName gives a
// step name too long for a file name.
var shortenedMessagesName = regexp.MustCompile(`(?i)%-[0-9a-f]{32}\.json$`)

// maxStepMessagesNameBytes keeps a messages file name, plus the ".tmp.<n>"
// suffix of the temporary file that an atomic write adds, within the 255
// bytes that common file systems allow.
const maxStepMessagesNameBytes = 240

// CancelRequestedFlag is a special flag used to indicate that a cancel request has been made.
const CancelRequestedFlag = "CANCEL_REQUESTED"

var _ dagrun.Attempt = (*Attempt)(nil)

// Attempt manages an append-only status file with read, write, and compaction capabilities.
// It provides thread-safe operations and supports metrics collection.
type Attempt struct {
	id        string                            // Attempt ID, extracted from the file path
	file      string                            // Path to the status file
	writer    *Writer                           // Writer for appending status updates
	mu        sync.RWMutex                      // Mutex for thread safety
	cache     *fileutil.Cache[*ir.DAGRunStatus] // Optional cache for read operations
	isClosing atomic.Bool                       // Flag to prevent writes during Close/Compact
	// appended counts the records written since the file was opened or compacted.
	appended int
	// parked is whether the last record written is of a run that has finished
	// or waits for a person.
	parked bool
	dag    *ir.DAG // DAG associated with the status file

	// artifactRoot is the configured global artifact directory, where this
	// attempt records its run in the artifact index. Empty disables indexing.
	artifactRoot string
	// paths converts the paths of the record between the forms that callers
	// and the file hold.
	paths runpath.Mapper
	// maxSize is the file size above which compactIfLargeLocked compacts.
	maxSize int64
	// retryMarkers is where a write that makes the run a retry candidate
	// marks it first.
	retryMarkers retryMarkers
}

// AttemptOption configures an Attempt.
type AttemptOption func(*Attempt)

// WithArtifactRoot sets the global artifact directory used for index records.
func WithArtifactRoot(dir string) AttemptOption {
	return func(att *Attempt) {
		att.artifactRoot = dir
	}
}

// withRetryMarkers sets where the attempt marks its run for retry.
func withRetryMarkers(markers retryMarkers) AttemptOption {
	return func(att *Attempt) {
		att.retryMarkers = markers
	}
}

// ID implements models.Attempt.
func (att *Attempt) ID() string {
	return att.id
}

// SetDAG sets the DAG for this attempt. Must be called before Open for DAG to be persisted.
func (att *Attempt) SetDAG(dag *ir.DAG) {
	att.dag = dag
}

// NewAttempt creates a new Run for the specified file.
func NewAttempt(file string, cache *fileutil.Cache[*ir.DAGRunStatus], opts ...AttemptOption) (*Attempt, error) {
	dirName := filepath.Base(filepath.Dir(file))
	attemptID, ok := attemptIDFromDir(dirName)
	if !ok {
		return nil, fmt.Errorf("invalid file path for run data: %s", file)
	}
	att := &Attempt{id: attemptID, file: file, cache: cache, maxSize: statusFileMaxSize}
	for _, opt := range opts {
		if opt != nil {
			opt(att)
		}
	}
	return att, nil
}

// Dir returns the directory of the attempt.
func (att *Attempt) Dir() string {
	return filepath.Dir(att.file)
}

// Exists reports whether the attempt has a status. A status counts once its line
// ends with a newline: the status file is created when the attempt is opened, and
// a crash during the first write can leave part of a line.
func (att *Attempt) Exists() bool {
	return statusFileExists(att.file)
}

// statusFileExists reports whether the status file at path holds a status.
func statusFileExists(path string) bool {
	// The size comes from the open file, as a compaction can replace the file
	// at path between a stat and an open.
	f, err := openStatusFileWithRetry(path)
	if err != nil {
		if os.IsNotExist(err) {
			return false
		}
		// A file that cannot be read is taken to hold a status unless it is
		// empty.
		info, statErr := statStatusFile(path)
		if statErr != nil {
			return !os.IsNotExist(statErr)
		}
		return info.Size() > 0
	}
	defer func() {
		_ = f.Close()
	}()
	info, err := f.Stat()
	if err != nil {
		return true
	}
	if info.Size() == 0 {
		return false
	}
	complete, err := holdsCompleteLine(f, info.Size())
	return err != nil || complete
}

// holdsCompleteLine reports whether the first size bytes of the open file
// hold a line that ends with a newline.
func holdsCompleteLine(f *os.File, size int64) (bool, error) {
	if size <= 0 {
		return false, nil
	}
	last := make([]byte, 1)
	if _, err := f.ReadAt(last, size-1); err != nil {
		return false, err
	}
	if last[0] == '\n' {
		return true, nil
	}
	reader := bufio.NewReader(io.NewSectionReader(f, 0, size))
	for {
		_, err := reader.ReadSlice('\n')
		switch {
		case err == nil:
			return true, nil
		case errors.Is(err, io.EOF):
			return false, nil
		case !errors.Is(err, bufio.ErrBufferFull):
			return false, err
		}
	}
}

// ModTime returns the last modification time of the status file.
// This is used to determine when the file was last updated.
func (att *Attempt) ModTime() (time.Time, error) {
	info, err := os.Stat(att.file)
	if err != nil {
		return time.Time{}, err
	}
	return info.ModTime(), nil
}

// ReadDAG implements models.Attempt.
func (att *Attempt) ReadDAG(_ context.Context) (*ir.DAG, error) {
	// Determine the path to the DAG definition file
	dir := filepath.Dir(att.file)
	dagFile := filepath.Join(dir, DAGDefinition)

	// Check if the file exists
	if _, err := os.Stat(dagFile); err != nil {
		if os.IsNotExist(err) {
			return nil, fmt.Errorf("DAG definition file not found: %w", err)
		}
		return nil, fmt.Errorf("failed to access DAG definition file: %w", err)
	}

	// Read the file
	data, err := fileutil.ReadFile(dagFile)
	if err != nil {
		return nil, fmt.Errorf("failed to read DAG definition file: %w", err)
	}

	// Parse the JSON data
	var dag ir.DAG
	if err := json.Unmarshal(data, &dag); err != nil {
		return nil, fmt.Errorf("failed to unmarshal DAG definition: %w", err)
	}

	return &dag, nil
}

// Open initializes the status file for writing. It returns an error if the file is already open.
// The context can be used to cancel the operation.
func (att *Attempt) Open(ctx context.Context) error {
	att.mu.Lock()
	defer att.mu.Unlock()

	if att.writer != nil {
		return fmt.Errorf("status file already open: %w", ErrStatusFileOpen)
	}

	// Ensure the directory exists
	dir := filepath.Dir(att.file)
	if err := fileutil.MkdirAll(dir, 0750); err != nil {
		return fmt.Errorf("failed to create directory %s: %w", dir, err)
	}

	// If it's a new file, create it
	if att.dag != nil {
		dagJSON, err := json.Marshal(att.dag)
		if err != nil {
			return fmt.Errorf("failed to marshal DAG definition: %w", err)
		}
		if err := fileutil.WriteFileAtomic(filepath.Join(dir, DAGDefinition), dagJSON, 0600); err != nil {
			return fmt.Errorf("failed to write DAG definition: %w", err)
		}
	} else {
		dag, err := att.ReadDAG(ctx)
		switch {
		case err == nil:
			att.dag = dag
		case !errors.Is(err, os.ErrNotExist):
			return fmt.Errorf("failed to restore DAG definition: %w", err)
		}
	}

	logger.Debug(ctx, "Initializing status file",
		tag.File(att.file))

	writer := NewWriter(att.file)

	if err := writer.Open(); err != nil {
		return fmt.Errorf("failed to open writer: %w", err)
	}

	att.writer = writer
	return nil
}

// Write adds a new status to the file. It returns an error if the file is not open
// or is currently being closed. The context can be used to cancel the operation.
func (att *Attempt) Write(ctx context.Context, status ir.DAGRunStatus) error {
	// Check if we're closing before acquiring the mutex to reduce contention
	if att.isClosing.Load() {
		return fmt.Errorf("cannot write while file is closing: %w", ErrStatusFileNotOpen)
	}

	att.mu.Lock()
	defer att.mu.Unlock()

	if att.writer == nil {
		return fmt.Errorf("status file not open: %w", ErrStatusFileNotOpen)
	}

	ir.NormalizeDAGRunConditions(&status)
	ir.AbortHeld(&status)

	// The marker goes first, so that a crash between the writes leaves a
	// marker, which the scan judges from the stored status, and never a
	// candidate without one.
	if awaitsAutoRetry(status) {
		if err := att.retryMarkers.mark(att.file); err != nil {
			logger.Warn(ctx, "Failed to mark DAG-run for retry", tag.Error(err))
		}
	}

	stored := storedPaths(att.paths, status)
	att.parked = stored.Status.IsTerminal() || stored.Status == ir.Waiting
	if !att.parked || !att.replaceLocked(ctx, &stored) {
		if err := att.appendLocked(ctx, &stored); err != nil {
			return err
		}
	}

	// Invalidate cache after successful write
	if att.cache != nil {
		att.cache.Invalidate(att.file)
	}

	if err := updateRetryCandidateFromStatus(att.file, status); err != nil {
		logger.Warn(ctx, "Failed to update DAG-run retry candidate", tag.Error(err))
		if dirtyErr := markRetryCandidatesDirty(att.file); dirtyErr != nil {
			logger.Warn(ctx, "Failed to mark DAG-run retry candidates dirty", tag.Error(dirtyErr))
		}
	}

	if err := updateLatestAttemptPointer(ctx, att.file); err != nil {
		logger.Warn(ctx, "Failed to update DAG-run latest attempt pointer", tag.Error(err))
	}

	if err := att.updateArtifactIndex(status); err != nil {
		logger.Warn(ctx, "Failed to update DAG-run artifact index", tag.Error(err))
	}

	return nil
}

// replaceLocked writes the record of a parked run by replacing the status
// file with a file that holds only this record, and reports whether it did.
// Others may change the run as soon as they can read that it is parked, so the
// attempt must not write again: a later compaction could put this record back
// over their change.
// Must be called with the write lock held.
func (att *Attempt) replaceLocked(ctx context.Context, record *ir.DAGRunStatus) bool {
	replaced, err := att.compactStatusLocked(ctx, record)
	if err != nil {
		logger.Warn(ctx, "Failed to compact status file", tag.Error(err))
	}
	return replaced
}

// appendLocked adds the record to the status file.
// Must be called with the write lock held.
func (att *Attempt) appendLocked(ctx context.Context, record *ir.DAGRunStatus) error {
	if !att.writer.IsOpen() {
		if err := att.writer.Open(); err != nil {
			return fmt.Errorf("%w: reopen status file: %w", ErrWriteFailed, err)
		}
	}
	if err := att.writer.prepareAppend(); err != nil {
		return fmt.Errorf("%w: reopen status file: %w", ErrWriteFailed, err)
	}
	if err := att.writer.Write(ctx, *record); err != nil {
		return fmt.Errorf("%w: %w", ErrWriteFailed, err)
	}
	att.appended++
	if !att.parked {
		att.compactIfLargeLocked(ctx, record)
	}
	return nil
}

// compactIfLargeLocked replaces the status file with a file that holds only
// the given record, the last one written, when the file is larger than
// statusFileMaxSize. A run that repeats a step without end appends records for
// years. At least two records must follow a compaction, so that a record that
// is itself larger than the limit does not make each write compact.
// Must be called with the write lock held.
func (att *Attempt) compactIfLargeLocked(ctx context.Context, last *ir.DAGRunStatus) {
	if att.appended < 2 {
		return
	}
	info, err := os.Stat(att.file)
	if err != nil || info.Size() <= att.maxSize {
		return
	}
	if _, err := att.compactStatusLocked(ctx, last); err != nil {
		logger.Warn(ctx, "Failed to compact status file", tag.Error(err))
	}
}

// updateArtifactIndex records a finished run in the artifact index.
//
// Runs are indexed only once they finish and only when they left something
// behind, so that a listing never surfaces a directory with nothing in it.
// Directories written before the date layout have no place in the index and
// are skipped.
func (att *Attempt) updateArtifactIndex(status ir.DAGRunStatus) error {
	// NotStarted is not active either, so testing IsActive alone would index a
	// run before it has run. A retry reuses a directory that already holds the
	// previous attempt's files, so the emptiness check below does not catch it.
	if att.artifactRoot == "" || status.ArchiveDir == "" ||
		status.Status == ir.NotStarted || status.Status.IsActive() {
		return nil
	}
	// Only a root run is indexed. A child's artifacts are reached through its
	// root, and listing them on their own would name a root the viewer may not
	// see. A zero root is a root run whose writer did not set it.
	if root := status.Root; !root.Zero() && root != ir.NewDAGRunRef(status.Name, status.DAGRunID) {
		return nil
	}
	metaPath, ok := artifactpath.MetaPath(att.artifactRoot, status.ArchiveDir)
	if !ok {
		return nil
	}
	hasEntries, err := artifact.DirHasEntries(status.ArchiveDir)
	if err != nil || !hasEntries {
		return err
	}
	record := artifact.RecordFromStatus(status)
	record.Dir = att.paths.StoreArtifact(record.Dir)
	return artifact.WriteRecord(metaPath, record)
}

// Close properly closes the status file, performs compaction, and invalidates the cache.
// It does not compact the file of a parked run, which others may have changed since.
// It's safe to call Close multiple times. The context can be used to cancel the operation.
func (att *Attempt) Close(ctx context.Context) error {
	// Set the closing flag to prevent new writes
	att.isClosing.Store(true)
	defer att.isClosing.Store(false)

	att.mu.Lock()
	defer att.mu.Unlock()

	if att.writer == nil {
		return nil
	}

	// Create a copy to avoid nil dereference in deferred function
	w := att.writer
	att.writer = nil

	// Close the writer before compaction so Windows can replace the file.
	if closeErr := w.Close(ctx); closeErr != nil {
		return fmt.Errorf("failed to close writer: %w", closeErr)
	}

	if !att.parked {
		// Attempt to compact the file
		if compactErr := att.compactLocked(ctx); compactErr != nil {
			logger.Warn(ctx, "Failed to compact file during close",
				tag.Error(compactErr))
			// Continue with close even if compaction fails
		}
	}

	// Invalidate the cache
	if att.cache != nil {
		att.cache.Invalidate(att.file)
	}

	return nil
}

// Compact performs file compaction to optimize storage and read performance.
// It's safe to call while the file is open or closed. The context can be used to cancel the operation.
func (att *Attempt) Compact(ctx context.Context) error {
	// Set the closing flag to prevent new writes during compaction
	att.isClosing.Store(true)
	defer att.isClosing.Store(false)

	att.mu.Lock()
	defer att.mu.Unlock()

	return att.compactLocked(ctx)
}

// compactLocked performs actual compaction with the lock already held
func (att *Attempt) compactLocked(ctx context.Context) error {
	_, err := att.compactStatusLocked(ctx, nil)
	return err
}

// compactStatusLocked replaces the file with one record. The record is last
// when it is not nil; otherwise it is the last valid record that the file holds.
// It reports whether it replaced the file, which can also come with an error.
func (att *Attempt) compactStatusLocked(ctx context.Context, last *ir.DAGRunStatus) (replaced bool, retErr error) {
	reopenWriter := att.writer
	if reopenWriter != nil {
		att.writer = nil
		if err := reopenWriter.close(); err != nil {
			att.writer = reopenWriter
			return false, fmt.Errorf("failed to close writer before compaction: %w", err)
		}
		defer func() {
			// The writer stays set even when it cannot open, so that the next
			// Write opens it again.
			att.writer = reopenWriter
			if err := reopenWriter.Open(); err != nil {
				reopenErr := fmt.Errorf("failed to reopen writer after compaction: %w", err)
				if retErr != nil {
					retErr = errors.Join(retErr, reopenErr)
					return
				}
				retErr = reopenErr
			}
		}()
	}

	status, shouldCompact := last, true
	if last == nil {
		var err error
		status, shouldCompact, err = att.statusForCompactionLocked(ctx)
		if err == io.EOF {
			return false, nil // Empty file, nothing to compact
		}
		if err != nil {
			return false, fmt.Errorf("%w: %s: %v", ErrCompactFailed, att.file, err)
		}
	}
	if !shouldCompact {
		return false, nil
	}

	// Create a temporary file in the same directory
	dir := filepath.Dir(att.file)
	tempFile, err := os.CreateTemp(dir, compactTempPattern)
	if err != nil {
		return false, fmt.Errorf("failed to create temp file: %w", err)
	}
	tempFilePath := tempFile.Name()

	// Close the temp file so we can use our writer
	if err := tempFile.Close(); err != nil {
		return false, fmt.Errorf("failed to close temp file: %w", err)
	}

	// Ensure temp file is cleaned up on error
	success := false
	defer func() {
		if !success {
			if removeErr := fileutil.Remove(tempFilePath); removeErr != nil {
				logger.Error(ctx, "Failed to remove temp file", tag.Error(removeErr))
			}
		}
	}()

	// Write the compacted data to the temp file
	writer := NewWriter(tempFilePath)

	if err := writer.Open(); err != nil {
		return false, fmt.Errorf("failed to open temp file writer: %w", err)
	}

	if err := writer.Write(ctx, *status); err != nil {
		_ = writer.close() // Best effort close
		return false, fmt.Errorf("failed to write compacted data: %w", err)
	}

	if err := writer.close(); err != nil {
		return false, fmt.Errorf("failed to close temp file writer: %w", err)
	}

	// Use atomic rename for safer file replacement
	if err := safeRename(tempFilePath, att.file); err != nil {
		return false, fmt.Errorf("failed to replace original file: %w", err)
	}

	// Invalidate the cache after successful compaction
	if att.cache != nil {
		att.cache.Invalidate(att.file)
	}

	att.appended = 0
	success = true
	// A running attempt keeps appending to the new file, whose directory
	// entry must therefore survive a crash.
	if err := fileutil.SyncDir(filepath.Dir(att.file)); err != nil {
		return true, fmt.Errorf("failed to sync status directory: %w", err)
	}
	return true, nil
}

// statusForCompactionLocked reads the current file and reports whether a
// replacement would change its compacted contents.
func (att *Attempt) statusForCompactionLocked(ctx context.Context) (*ir.DAGRunStatus, bool, error) {
	latest, err := readLatestStatus(ctx, att.file)
	if err != nil {
		return nil, false, err
	}
	return latest.Status, !latest.OnlyRecord, nil
}

// safeRename safely replaces the target file with the source file,
// handling platform-specific differences
func safeRename(source, target string) error {
	if err := fileutil.ReplaceFile(source, target); err != nil {
		if _, statErr := os.Stat(target); statErr == nil {
			return fmt.Errorf("failed to remove target file: %w", err)
		}
		return err
	}
	return nil
}

// ReadStatus reads the latest status from the file, using cache if available.
// The context can be used to cancel the operation.
func (att *Attempt) ReadStatus(ctx context.Context) (*ir.DAGRunStatus, error) {
	// Try to use cache first if available
	if att.cache != nil {
		status, cacheErr := att.cache.LoadLatest(att.file, func() (*ir.DAGRunStatus, error) {
			att.mu.RLock()
			defer att.mu.RUnlock()
			return att.parseLocked(ctx)
		})

		if cacheErr == nil {
			return status, nil
		}
	}

	return att.ReadStatusUncached(ctx)
}

// ReadStatusUncached reads the latest status without retaining it in the shared cache.
func (att *Attempt) ReadStatusUncached(ctx context.Context) (*ir.DAGRunStatus, error) {
	att.mu.RLock()
	defer att.mu.RUnlock()
	latest, noLine, parseErr := readLatestStatusSnapshot(ctx, att.file)
	if parseErr != nil {
		if errors.Is(parseErr, io.EOF) {
			// A file that held no complete line has no status yet, as before
			// the first write of a new attempt, so the error matches
			// ErrNoStatusData too.
			if noLine {
				return nil, fmt.Errorf("%w: %w", dagrun.ErrCorruptedStatusData, dagrun.ErrNoStatusData)
			}
			return nil, dagrun.ErrCorruptedStatusData
		}
		return nil, fmt.Errorf("failed to parse status file: %w", parseErr)
	}

	resolvePaths(att.paths, latest.Status)
	return latest.Status, nil
}

// parseLocked reads the status file and returns the last valid status.
// Must be called with a lock (read or write) already held.
func (att *Attempt) parseLocked(ctx context.Context) (*ir.DAGRunStatus, error) {
	status, err := parseStatusFileWithContext(ctx, att.file)
	if err != nil {
		return nil, err
	}
	resolvePaths(att.paths, status)
	return status, nil
}

// ParseStatusFile reads the status file and returns the last valid status.
// The bufferSize parameter controls the size of the read buffer.
func ParseStatusFile(file string) (*ir.DAGRunStatus, error) {
	return parseStatusFileWithContext(context.Background(), file)
}

func parseStatusFileWithContext(ctx context.Context, file string) (*ir.DAGRunStatus, error) {
	latest, err := readLatestStatus(ctx, file)
	if err != nil {
		return nil, err
	}
	return latest.Status, nil
}

// readLatestStatus reads the newest status in the file. It returns io.EOF when
// the file holds none.
func readLatestStatus(ctx context.Context, file string) (statusfile.Latest, error) {
	latest, _, err := readLatestStatusSnapshot(ctx, file)
	return latest, err
}

// readLatestStatusSnapshot is readLatestStatus that also reports, when the
// file holds no status, whether the contents it read held no complete line,
// as a file before its first write does.
func readLatestStatusSnapshot(ctx context.Context, file string) (latest statusfile.Latest, noLine bool, err error) {
	f, err := openStatusFileWithRetry(file)
	if err != nil {
		return statusfile.Latest{}, false, fmt.Errorf("%w: %w", ErrReadFailed, err)
	}
	defer func() {
		_ = f.Close()
	}()
	info, err := f.Stat()
	if err != nil {
		return statusfile.Latest{}, false, fmt.Errorf("%w: %w", ErrReadFailed, err)
	}
	latest, err = statusfile.ReadLatest(ctx, f, info.Size())
	if errors.Is(err, io.EOF) {
		complete, lineErr := holdsCompleteLine(f, info.Size())
		return latest, lineErr == nil && !complete, err
	}
	if err != nil {
		return statusfile.Latest{}, false, fmt.Errorf("%w: %w", ErrReadFailed, err)
	}
	return latest, false, nil
}

func openStatusFileWithRetry(path string) (*os.File, error) {
	var file *os.File
	err := retryReplacedStatusRead(path, func() error {
		opened, err := os.Open(path) //nolint:gosec
		if err != nil {
			return err
		}
		file = opened
		return nil
	})
	if err != nil {
		return nil, err
	}
	return file, nil
}

// statStatusFile returns the file info of the status file at path, with the
// retries of a status read.
func statStatusFile(path string) (os.FileInfo, error) {
	var info os.FileInfo
	err := retryReplacedStatusRead(path, func() error {
		var err error
		info, err = os.Stat(path)
		return err
	})
	return info, err
}

// retryReplacedStatusRead runs op, a read of the status file at path, with
// retryTransientStatusRead. On Windows, it runs op again when the file is
// missing while a compaction may be replacing it.
func retryReplacedStatusRead(path string, op func() error) error {
	err := retryTransientStatusRead(op)
	if runtime.GOOS != "windows" {
		return err
	}
	// Replacing a file is not atomic for readers on Windows: while a
	// compaction renames its temporary file over the status file, the status
	// file can be missing for a moment. The read looks again while the
	// temporary file is there, and once after it is gone, as the rename that
	// took it put the new status file in place.
	wait := 10 * time.Millisecond
	for range statusMissingRetries {
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		underway := compactionUnderway(filepath.Dir(path))
		if underway {
			time.Sleep(wait)
			wait *= 2
		}
		err = retryTransientStatusRead(op)
		if !underway {
			return err
		}
	}
	return err
}

// compactionUnderway reports whether dir holds the temporary file of a
// compaction, which the compaction renames over the status file.
func compactionUnderway(dir string) bool {
	// A listing that fails, as of a directory that is being removed, is not
	// retried: the read then looks once more without waiting.
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if matched, _ := filepath.Match(compactTempPattern, entry.Name()); matched {
			return true
		}
	}
	return false
}

func retryTransientStatusRead(op func() error) error {
	err := op()
	if err == nil || !isTransientStatusReadError(err) {
		return err
	}

	wait := 10 * time.Millisecond
	for range 12 {
		time.Sleep(wait)
		err = op()
		if err == nil || !isTransientStatusReadError(err) {
			return err
		}
		wait *= 2
		if wait > 100*time.Millisecond {
			wait = 100 * time.Millisecond
		}
	}

	return err
}

func isTransientStatusReadError(err error) bool {
	if runtime.GOOS != "windows" || err == nil {
		return false
	}
	if errors.Is(err, os.ErrNotExist) {
		return false
	}

	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "used by another process") ||
		strings.Contains(msg, "cannot access the file") ||
		strings.Contains(msg, "access is denied") ||
		strings.Contains(msg, "sharing violation")
}

// Abort implements models.Attempt.
// It creates a flag to indicate that the attempt should be canceled. An
// attempt whose directory was removed stays removed: Abort then returns an
// error satisfying fs.ErrNotExist.
func (att *Attempt) Abort(ctx context.Context) error {
	cancelFile := filepath.Join(filepath.Dir(att.file), CancelRequestedFlag)
	if _, err := os.Stat(cancelFile); err == nil {
		return nil
	}
	if err := fileutil.WriteFileAtomic(cancelFile, []byte{}, 0600); err != nil {
		return fmt.Errorf("failed to create cancel request file: %w", err)
	}
	logger.Info(ctx, "Cancel request created for attempt",
		tag.AttemptID(att.id),
		tag.File(cancelFile))
	return nil
}

// IsAborting checks if a cancel request has been made for this attempt.
func (att *Attempt) IsAborting(ctx context.Context) (bool, error) {
	cancelFile := filepath.Join(filepath.Dir(att.file), CancelRequestedFlag)
	if _, err := os.Stat(cancelFile); err != nil {
		if os.IsNotExist(err) {
			return false, nil // No cancel request found
		}
		return false, fmt.Errorf("failed to check cancel request file: %w", err)
	}

	logger.Info(ctx, "Cancel request found for attempt",
		tag.AttemptID(att.id),
		tag.File(cancelFile))
	return true, nil
}

// Hidden returns true if the attempt is hidden from normal operations.
func (att *Attempt) Hidden() bool {
	att.mu.RLock()
	defer att.mu.RUnlock()

	// Check if the directory name starts with a dot
	dir := filepath.Dir(att.file)
	baseName := filepath.Base(dir)
	return strings.HasPrefix(baseName, ".")
}

// Hide renames the attempt directory to hide it from normal operations.
// It prefixes the directory name with a dot to make it hidden.
func (att *Attempt) Hide(ctx context.Context) error {
	att.mu.Lock()
	defer att.mu.Unlock()

	// Cannot hide if attempt is open
	if att.writer != nil {
		return fmt.Errorf("cannot hide open attempt: %w", ErrStatusFileOpen)
	}

	// Get current directory path
	currentDir := filepath.Dir(att.file)
	baseName := filepath.Base(currentDir)

	// Check if already hidden (idempotent)
	if strings.HasPrefix(baseName, ".") {
		return nil
	}

	// Add dot prefix to hide the directory
	newBaseName := "." + baseName
	newDir := filepath.Join(filepath.Dir(currentDir), newBaseName)

	// Check if target already exists
	if _, err := os.Stat(newDir); err == nil {
		return fmt.Errorf("target directory already exists: %s", newDir)
	}

	// Perform atomic rename
	if err := safeRename(currentDir, newDir); err != nil {
		return fmt.Errorf("failed to hide attempt: %w", err)
	}

	// Update internal file path
	att.file = filepath.Join(newDir, filepath.Base(att.file))

	// Invalidate cache if present
	if att.cache != nil {
		att.cache.Invalidate(att.file)
	}

	// Log the operation
	logger.Info(ctx, "Hidden attempt",
		tag.AttemptID(att.id),
		slog.String("from", currentDir),
		slog.String("to", newDir))

	return nil
}

// dagRunDir returns the directory shared by all attempts in the DAG run.
func (att *Attempt) dagRunDir() string {
	return filepath.Dir(filepath.Dir(att.file))
}

// WriteOutputs writes the collected step outputs to outputs.json.
// If outputs is nil or has no output entries, no file is created.
func (att *Attempt) WriteOutputs(_ context.Context, outputs *ir.DAGRunOutputs) error {
	if outputs == nil || len(outputs.Outputs) == 0 {
		return nil
	}

	dir := filepath.Dir(att.file)
	outputsFile := filepath.Join(dir, OutputsFile)

	data, err := json.MarshalIndent(outputs, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal outputs: %w", err)
	}

	if err := fileutil.WriteFileAtomic(outputsFile, data, 0600); err != nil {
		return fmt.Errorf("failed to write outputs file: %w", err)
	}

	return nil
}

// ReadOutputs reads the collected step outputs from outputs.json.
// Returns nil if the file does not exist or if the file is in old format (no metadata field).
func (att *Attempt) ReadOutputs(_ context.Context) (*ir.DAGRunOutputs, error) {
	dir := filepath.Dir(att.file)
	outputsFile := filepath.Join(dir, OutputsFile)

	data, err := fileutil.ReadFile(outputsFile)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read outputs file: %w", err)
	}

	var outputs ir.DAGRunOutputs
	if err := json.Unmarshal(data, &outputs); err != nil {
		return nil, fmt.Errorf("failed to unmarshal outputs: %w", err)
	}

	// Ignore old format (no metadata) - returns nil
	if outputs.Metadata.DAGRunID == "" {
		return nil, nil
	}

	return &outputs, nil
}

// WriteStepMessages writes LLM messages for a single step.
// Messages are stored at the dag-run level in a messages/ directory for retry persistence.
func (att *Attempt) WriteStepMessages(_ context.Context, stepName string, messages []ir.LLMMessage) error {
	if len(messages) == 0 {
		return nil
	}

	// Store at dag-run level (parent of attempt directory) for retry persistence
	messagesDir := filepath.Join(att.dagRunDir(), MessagesDir)

	if err := os.MkdirAll(messagesDir, 0750); err != nil {
		return fmt.Errorf("failed to create messages directory: %w", err)
	}

	file := filepath.Join(messagesDir, stepMessagesName(stepName))
	data, err := json.MarshalIndent(messages, "", "  ")
	if err != nil {
		return fmt.Errorf("failed to marshal messages: %w", err)
	}

	if err := fileutil.WriteFileAtomic(file, data, 0600); err != nil {
		return fmt.Errorf("failed to write messages file: %w", err)
	}

	return nil
}

// ReadStepMessages reads LLM messages for a single step.
// Messages are stored at the dag-run level in a messages/ directory for retry persistence.
// Returns nil if no messages exist for the step.
func (att *Attempt) ReadStepMessages(_ context.Context, stepName string) ([]ir.LLMMessage, error) {
	// Read from dag-run level (parent of attempt directory) for retry persistence
	dir := filepath.Join(att.dagRunDir(), MessagesDir)
	file := filepath.Join(dir, stepMessagesName(stepName))

	data, err := fileutil.ReadFile(file)
	if os.IsNotExist(err) {
		// Earlier versions joined the raw step name to dir, which cleaned it,
		// so a step such as ./fetch kept its messages in fetch.json. A raw
		// name with a ".." segment or in the shortened form names another
		// step's file.
		rel, relErr := filepath.Rel(dir, filepath.Join(dir, stepName+".json"))
		if relErr == nil && !slices.Contains(strings.Split(filepath.ToSlash(stepName), "/"), "..") && !shortenedMessagesName.MatchString(rel) {
			if raw, ok := fileutil.LegacyEntry(dir, rel); ok {
				data, err = fileutil.ReadFile(filepath.Join(dir, raw))
			}
		}
	}
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to read messages file: %w", err)
	}

	var messages []ir.LLMMessage
	if err := json.Unmarshal(data, &messages); err != nil {
		return nil, fmt.Errorf("failed to unmarshal messages: %w", err)
	}

	return messages, nil
}

// stepMessagesName returns the name of the file that holds a step's messages.
// A name that escaping makes too long for a file name is cut short and ends in
// "%-" and a hash of the step name. EscapeName writes every "%" as %XX, so no
// other step's file name holds "%-".
func stepMessagesName(stepName string) string {
	name := fileutil.EscapeName(stepName + ".json")
	if len(name) <= maxStepMessagesNameBytes {
		return name
	}
	sum := sha256.Sum256([]byte(stepName))
	suffix := "%-" + hex.EncodeToString(sum[:16]) + ".json"
	cut := maxStepMessagesNameBytes - len(suffix)
	for cut > 0 && !utf8.RuneStart(name[cut]) {
		cut--
	}
	return name[:cut] + suffix
}
