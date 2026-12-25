// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrunindex

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/stringutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/dagrun/statusfile"
	indexv1 "github.com/dagucloud/dagu/v2/proto/index/v1"
	"golang.org/x/sync/singleflight"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

const (
	// IndexFileName is the name of the DAG run index file.
	IndexFileName = ".dagrun.index"
	// IndexVersion is the current index format version.
	IndexVersion = 9
	// MinRunsForIndex is the minimum number of runs needed to create an index.
	MinRunsForIndex = 10

	dagRunDirPrefix        = "dag-run_"
	attemptDirPrefix       = "a_"
	legacyAttemptDirPrefix = "attempt_"
	statusFile             = "status.jsonl"
)

var (
	reDAGRunDir  = regexp.MustCompile(`^` + dagRunDirPrefix + `(\d{8}_\d{6}Z)_(.*)$`)
	reAttemptDir = regexp.MustCompile(`^(?:` + regexp.QuoteMeta(attemptDirPrefix) + `|` + regexp.QuoteMeta(legacyAttemptDirPrefix) + `)(\d{8}_\d{6}_\d{3}Z)_(.*)$`)
	dayLoadGroup singleflight.Group
)

type dayLoadResult struct {
	entries   []Entry
	fromIndex bool
}

// ReadEach calls read for each index below n, possibly several at once. It
// returns the error of the lowest index that failed, or the error of ctx when
// ctx ends before every index is read.
type ReadEach func(ctx context.Context, n int, read func(i int) error) error

type readEachContextKey struct{}

// WithReadEach returns a context under which a day load reads the runs that
// its index misses through readEach.
func WithReadEach(ctx context.Context, readEach ReadEach) context.Context {
	return context.WithValue(ctx, readEachContextKey{}, readEach)
}

// readEachOf returns the ReadEach of ctx, or readOneByOne when it has none.
func readEachOf(ctx context.Context) ReadEach {
	if readEach, ok := ctx.Value(readEachContextKey{}).(ReadEach); ok {
		return readEach
	}
	return readOneByOne
}

// readOneByOne reads each index in turn, to the end, whether ctx ends or not.
func readOneByOne(_ context.Context, n int, read func(i int) error) error {
	for i := range n {
		if err := read(i); err != nil {
			return err
		}
	}
	return nil
}

// Entry holds a cached summary for a single DAG run.
type Entry struct {
	DagRunDir            string
	DagRunID             string
	LatestAttemptDir     string
	Status               ir.Status
	StartedAtUnix        int64
	FinishedAtUnix       int64
	Labels               []string
	Name                 string
	WorkerID             string
	LeaseAt              int64
	Params               string
	QueuedAt             string
	ScheduleTime         string
	TriggerType          ir.TriggerType
	TriggerActor         string
	CreatedAt            int64
	AttemptID            string
	AutoRetryCount       int
	ParentName           string
	ParentID             string
	AutoRetryLimit       int
	AutoRetryInterval    time.Duration
	AutoRetryBackoff     float64
	AutoRetryMaxInterval time.Duration
	ProcGroup            string
	DefinitionID         string
	BackfillID           string
	RetryDisabled        bool
	ArchiveDir           string
	Dates                []ir.DateValue
	latestStatusSize     int64
	latestStatusModTime  int64
	runDirModTime        int64
}

// TryLoadForDay attempts to load and validate the index for a day directory.
// dagRunDirs should be the result of os.ReadDir(dayDir). The runs that the
// index misses are read through the ReadEach of ctx, set by WithReadEach, or
// one at a time.
//
// Returns:
//   - (entries, true, nil) if a valid index was loaded or rebuilt successfully
//   - (entries, false, nil) if entries were computed but no index was written (active runs or <10 runs)
//   - (nil, false, nil) if the day has fewer than MinRunsForIndex runs
//   - (nil, false, err) on unexpected I/O errors during rebuild, or when the
//     ReadEach stops as ctx ends, after the finished runs read so far are
//     saved to the index, unless another load rewrote it meanwhile
func TryLoadForDay(ctx context.Context, dayDir string, dagRunDirs []os.DirEntry) ([]Entry, bool, error) {
	runDirs := filterDAGRunDirs(dagRunDirs)
	if len(runDirs) < MinRunsForIndex {
		return nil, false, nil
	}
	sort.Slice(runDirs, func(i, j int) bool {
		return runDirs[i].Name() < runDirs[j].Name()
	})

	readEach := readEachOf(ctx)
	load := func() (dayLoadResult, error) {
		indexPath := filepath.Join(dayDir, IndexFileName)
		idx, readErr := readIndex(indexPath)
		if readErr == nil && validateIndex(dayDir, idx, runDirs) {
			return dayLoadResult{
				entries:   protoToEntries(idx.Entries),
				fromIndex: true,
			}, nil
		}

		// The index does not cover the day exactly, which on an actively
		// scheduled day is the normal case. Reuse whatever it still describes
		// correctly and rescan only the remainder.
		var cached map[string]Entry
		indexedCount := 0
		if readErr == nil {
			cached = usableIndexEntries(dayDir, idx, runDirs)
			indexedCount = len(idx.Entries)
		}

		entries, fromIndex, rebuildErr := rebuildForDay(ctx, dayDir, dagRunDirs, cached, indexedCount, readEach)
		if rebuildErr != nil {
			return dayLoadResult{}, rebuildErr
		}
		return dayLoadResult{entries: entries, fromIndex: fromIndex}, nil
	}

	batchID, batched := persis.DAGRunListReadBatchID(ctx)
	if !batched {
		result, err := load()
		return result.entries, result.fromIndex, err
	}

	var loadKey strings.Builder
	loadKey.WriteString(strconv.FormatUint(batchID, 10))
	loadKey.WriteByte(0)
	loadKey.WriteString(filepath.Join(dayDir, IndexFileName))
	for _, runDir := range runDirs {
		loadKey.WriteByte(0)
		loadKey.WriteString(runDir.Name())
	}
	for {
		value, err, _ := dayLoadGroup.Do(loadKey.String(), func() (any, error) {
			return load()
		})
		if err != nil && ctx.Err() == nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
			// The caller that loaded the day for the batch ended, and this one
			// has not. The callers that waited load the day again, together.
			continue
		}
		if err != nil {
			return nil, false, err
		}

		result := value.(dayLoadResult)
		return result.entries, result.fromIndex, nil
	}
}

// RebuildForDay scans a day directory, discovers latest attempts, reads statuses,
// and writes the index if all runs are terminal.
func RebuildForDay(dayDir string, dagRunDirs []os.DirEntry) ([]Entry, bool, error) {
	return rebuildForDay(context.Background(), dayDir, dagRunDirs, nil, 0, readOneByOne)
}

// rebuildForDay scans a day directory, reusing the cached entries the caller has
// already validated against disk and reading status only for the runs those do
// not cover, through readEach. Passing a nil cache scans everything.
// indexedCount is how many entries the on-disk index holds, so an unchanged
// terminal subset can be detected and the rewrite skipped. When ctx ends the
// reads, it saves the finished runs read so far, unless another load rewrote
// the index meanwhile, and returns the error of ctx.
func rebuildForDay(ctx context.Context, dayDir string, dagRunDirs []os.DirEntry, cached map[string]Entry, indexedCount int, readEach ReadEach) ([]Entry, bool, error) {
	runDirs := filterDAGRunDirs(dagRunDirs)
	if len(runDirs) == 0 {
		return nil, false, nil
	}

	// Each run fills its own entry, so runs read at once keep their order. A
	// run with no readable status leaves its entry empty. Entries reused from
	// the index are set first, so reads that stop midway still keep them.
	entries := make([]Entry, len(runDirs))
	for i, rd := range runDirs {
		if cachedEntry, ok := cached[rd.Name()]; ok {
			entries[i] = cachedEntry
		}
	}
	err := readEach(ctx, len(runDirs), func(i int) error {
		rd := runDirs[i]
		if _, ok := cached[rd.Name()]; ok {
			return nil
		}

		runDir := filepath.Join(dayDir, rd.Name())
		runDirInfo, err := os.Stat(runDir)
		if err != nil {
			return nil
		}

		latestAttemptDir, err := findLatestAttempt(runDir)
		if err != nil {
			return fmt.Errorf("failed to find latest attempt in %s: %w", runDir, err)
		}
		if latestAttemptDir == "" {
			return nil
		}

		statusPath := filepath.Join(runDir, latestAttemptDir, statusFile)
		statusInfo, err := os.Stat(statusPath)
		if err != nil {
			return nil
		}
		status, err := parseStatusFile(statusPath)
		if err != nil {
			// Skip runs with unreadable status files; they'll be served from filesystem.
			return nil
		}

		// Parse dag run ID from directory name.
		dagRunID := parseDagRunID(rd.Name())

		// Parse timestamps.
		startedAt := parseTimeToUnix(status.StartedAt)
		finishedAt := parseTimeToUnix(status.FinishedAt)

		entries[i] = Entry{
			DagRunDir:            rd.Name(),
			DagRunID:             dagRunID,
			LatestAttemptDir:     latestAttemptDir,
			Status:               status.Status,
			StartedAtUnix:        startedAt,
			FinishedAtUnix:       finishedAt,
			Labels:               status.Labels,
			Name:                 status.Name,
			WorkerID:             status.WorkerID,
			LeaseAt:              status.LeaseAt,
			Params:               status.Params,
			QueuedAt:             status.QueuedAt,
			ScheduleTime:         status.ScheduleTime,
			TriggerType:          status.TriggerType,
			TriggerActor:         status.TriggerActor,
			CreatedAt:            status.CreatedAt,
			AttemptID:            status.AttemptID,
			AutoRetryCount:       status.AutoRetryCount,
			ParentName:           status.Parent.Name,
			ParentID:             status.Parent.ID,
			AutoRetryLimit:       status.AutoRetryLimit,
			AutoRetryInterval:    status.AutoRetryInterval,
			AutoRetryBackoff:     status.AutoRetryBackoff,
			AutoRetryMaxInterval: status.AutoRetryMaxInterval,
			ProcGroup:            status.ProcGroup,
			DefinitionID:         status.DAGDefinitionID(),
			BackfillID:           status.BackfillID,
			RetryDisabled:        status.RetryDisabled,
			Dates:                status.Dates,
			ArchiveDir:           status.ArchiveDir,
			latestStatusSize:     statusInfo.Size(),
			latestStatusModTime:  statusInfo.ModTime().UnixNano(),
			runDirModTime:        runDirInfo.ModTime().UnixNano(),
		}
		return nil
	})
	stopped := err != nil && ctx.Err() != nil && errors.Is(err, ctx.Err())
	if err != nil && !stopped {
		return nil, false, err
	}
	entries = slices.DeleteFunc(entries, func(entry Entry) bool { return entry.DagRunDir == "" })

	terminal := make([]Entry, 0, len(entries))
	reused := 0
	for _, entry := range entries {
		if _, ok := cached[entry.DagRunDir]; ok {
			reused++
			// Only terminal runs are ever written to the index, and the caller
			// has confirmed this entry still matches disk.
			terminal = append(terminal, entry)
		} else if !entry.Status.IsActive() {
			terminal = append(terminal, entry)
		}
	}
	if stopped {
		// No more runs are read, so the call still ends at once. The next load
		// reuses these entries and reads only the rest. An index that another
		// load wrote meanwhile may hold more, so it stays.
		if len(terminal) > reused && len(terminal) >= MinRunsForIndex {
			idx, readErr := readIndex(filepath.Join(dayDir, IndexFileName))
			if readErr != nil || len(idx.Entries) == indexedCount {
				_ = writeIndex(dayDir, terminal)
			}
		}
		return nil, false, err
	}

	// Persist the terminal subset. A day that still has active runs keeps an
	// index for everything already finished, so the next read only has to scan
	// the runs that are still moving. Requiring the whole day to be terminal
	// meant a single active run forfeited caching for every finished run beside
	// it, which never resolves on a frequently scheduled instance.
	if len(terminal) >= MinRunsForIndex {
		// Nothing new became terminal and the on-disk index holds exactly the
		// entries reused, so it already describes this subset. Rewriting would
		// make every read a durable write, because a partial index never
		// satisfies validateIndex and so always reaches this path.
		if reused == len(terminal) && reused == indexedCount {
			return entries, true, nil
		}

		if err := writeIndex(dayDir, terminal); err != nil {
			// Non-fatal: just don't write the index.
			return entries, false, nil
		}
		return entries, true, nil
	}

	return entries, false, nil
}

// DayIndex looks up the entries of a day's index one run at a time, from
// newer runs to older ones. The first lookup reads the index up to its run
// and keeps only the entries later lookups can reach, so memory stays bounded
// on a day of any size. Only the entries looked up are decoded.
type DayIndex struct {
	dayDir  string
	modTime time.Time
	// reach is the number of runs the lookups may visit.
	reach   int
	loaded  bool
	entries [][]byte
}

// Field numbers of the index messages, taken from their descriptors.
var (
	indexVersionField = (&indexv1.DAGRunIndex{}).ProtoReflect().Descriptor().Fields().ByName("version").Number()
	indexEntriesField = (&indexv1.DAGRunIndex{}).ProtoReflect().Descriptor().Fields().ByName("entries").Number()
	entryRunDirField  = (&indexv1.DAGRunIndexEntry{}).ProtoReflect().Descriptor().Fields().ByName("dag_run_dir").Number()
)

// NewDayIndex returns the index of dayDir for lookups that visit at most reach
// runs, or nil when the day has no index.
func NewDayIndex(dayDir string, reach int) *DayIndex {
	info, err := os.Stat(filepath.Join(dayDir, IndexFileName))
	if err != nil {
		return nil
	}
	return &DayIndex{dayDir: dayDir, modTime: info.ModTime(), reach: reach}
}

// Lookup returns the entry of the run in the directory runDir, created at
// created, when the index holds one that still matches disk. A run newer than
// the first one looked up is not found. A nil DayIndex holds no entries.
func (d *DayIndex) Lookup(runDir string, created time.Time) (Entry, bool) {
	// A run created after the index was written is not in it.
	if d == nil || created.After(d.modTime) {
		return Entry{}, false
	}
	if !d.loaded {
		d.loaded = true
		d.entries = readEncodedEntries(filepath.Join(d.dayDir, IndexFileName), runDir, d.reach)
	}

	i, found := slices.BinarySearchFunc(d.entries, []byte(runDir), func(entry, target []byte) int {
		entryRunDir, _ := encodedRunDir(entry)
		return bytes.Compare(entryRunDir, target)
	})
	if !found {
		return Entry{}, false
	}
	var protoEntry indexv1.DAGRunIndexEntry
	if err := proto.Unmarshal(d.entries[i], &protoEntry); err != nil {
		return Entry{}, false
	}
	entry := protoToEntry(&protoEntry)
	if !entryMatchesDisk(d.dayDir, entry) {
		return Entry{}, false
	}
	return entry, true
}

// readEncodedEntries reads an index of the current version up to the entry of
// the run directory through, and returns the last keep entries read, in the
// order written, which is by run directory. It returns nil when the index is
// unreadable.
func readEncodedEntries(indexPath, through string, keep int) [][]byte {
	file, err := os.Open(indexPath) //nolint:gosec // the index path is built from the day directory
	if err != nil {
		return nil
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil
	}
	reader := bufio.NewReader(file)

	last := []byte(through)
	kept := entryRing{keep: keep}
	var version uint64
	var entry []byte
	for {
		tag, err := binary.ReadUvarint(reader)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil
		}
		num, typ := protowire.DecodeTag(tag)
		if typ == protowire.VarintType {
			value, err := binary.ReadUvarint(reader)
			if err != nil {
				return nil
			}
			if num == indexVersionField {
				version = value
			}
			continue
		}
		if num != indexEntriesField || typ != protowire.BytesType {
			return nil
		}

		size, err := binary.ReadUvarint(reader)
		if err != nil || size > uint64(info.Size()) { //nolint:gosec // a file size is never negative
			return nil
		}
		entry = slices.Grow(entry[:0], int(size))[:size] //nolint:gosec // bounded by the file size
		if _, err := io.ReadFull(reader, entry); err != nil {
			return nil
		}
		runDir, ok := encodedRunDir(entry)
		if !ok {
			return nil
		}
		// Entries after this one sort after through as well.
		if bytes.Compare(runDir, last) > 0 {
			break
		}
		kept.push(entry)
	}
	if version != IndexVersion {
		return nil
	}
	return kept.ordered()
}

// entryRing keeps the last keep entries pushed, reusing the space of the ones
// it drops.
type entryRing struct {
	keep    int
	entries [][]byte
	next    int
}

func (r *entryRing) push(entry []byte) {
	if r.keep <= 0 {
		return
	}
	if len(r.entries) < r.keep {
		r.entries = append(r.entries, slices.Clone(entry))
		return
	}
	r.entries[r.next] = append(r.entries[r.next][:0], entry...)
	r.next = (r.next + 1) % r.keep
}

// ordered returns the kept entries in the order pushed.
func (r *entryRing) ordered() [][]byte {
	return slices.Concat(r.entries[r.next:], r.entries[:r.next])
}

// encodedRunDir returns the run directory name of an encoded index entry.
func encodedRunDir(entry []byte) ([]byte, bool) {
	for len(entry) > 0 {
		num, typ, n := protowire.ConsumeTag(entry)
		if n < 0 {
			return nil, false
		}
		entry = entry[n:]
		if num == entryRunDirField && typ == protowire.BytesType {
			runDir, n := protowire.ConsumeBytes(entry)
			return runDir, n >= 0
		}
		n = protowire.ConsumeFieldValue(num, typ, entry)
		if n < 0 {
			return nil, false
		}
		entry = entry[n:]
	}
	return nil, false
}

// DeleteIndex removes the .dagrun.index file from a day directory.
func DeleteIndex(dayDir string) {
	_ = fileutil.Remove(filepath.Join(dayDir, IndexFileName))
}

func readIndex(indexPath string) (*indexv1.DAGRunIndex, error) {
	data, err := fileutil.ReadFile(indexPath)
	if err != nil {
		return nil, err
	}
	var idx indexv1.DAGRunIndex
	if err := proto.Unmarshal(data, &idx); err != nil {
		return nil, err
	}
	if idx.Version != IndexVersion {
		return nil, fmt.Errorf("version mismatch: got %d, want %d", idx.Version, IndexVersion)
	}
	return &idx, nil
}

// usableIndexEntries returns the index entries that still match disk, keyed by
// run directory name. Entries whose run directory has gone, or whose run
// directory or status file has changed since the index was written, are left out
// so the caller rescans exactly those runs.
//
// Each check costs two stats, against a read plus a JSON parse for a rescan.
func usableIndexEntries(dayDir string, idx *indexv1.DAGRunIndex, runDirs []os.DirEntry) map[string]Entry {
	if idx == nil || len(idx.Entries) == 0 {
		return nil
	}

	fsSet := make(map[string]struct{}, len(runDirs))
	for _, d := range runDirs {
		fsSet[d.Name()] = struct{}{}
	}

	usable := make(map[string]Entry, len(idx.Entries))
	for _, entry := range protoToEntries(idx.Entries) {
		if _, ok := fsSet[entry.DagRunDir]; !ok {
			continue
		}
		if !entryMatchesDisk(dayDir, entry) {
			continue
		}
		usable[entry.DagRunDir] = entry
	}
	return usable
}

// entryMatchesDisk reports whether an index entry still describes what is on
// disk. A retried run gains an attempt, which changes the run directory mtime,
// so a stale entry is rejected and rescanned.
func entryMatchesDisk(dayDir string, entry Entry) bool {
	runDir := filepath.Join(dayDir, entry.DagRunDir)
	runDirInfo, err := os.Stat(runDir)
	if err != nil || runDirInfo.ModTime().UnixNano() != entry.runDirModTime {
		return false
	}

	statusInfo, err := os.Stat(filepath.Join(runDir, entry.LatestAttemptDir, statusFile))
	if err != nil {
		return false
	}
	return statusInfo.Size() == entry.latestStatusSize &&
		statusInfo.ModTime().UnixNano() == entry.latestStatusModTime
}

func validateIndex(dayDir string, idx *indexv1.DAGRunIndex, runDirs []os.DirEntry) bool {
	if len(idx.Entries) != len(runDirs) {
		return false
	}

	// Build set of run dir names from filesystem.
	fsSet := make(map[string]struct{}, len(runDirs))
	for _, d := range runDirs {
		fsSet[d.Name()] = struct{}{}
	}

	for _, e := range idx.Entries {
		if _, ok := fsSet[e.DagRunDir]; !ok {
			return false
		}

		// Validate run directory mtime (changes when new attempts are created).
		runDir := filepath.Join(dayDir, e.DagRunDir)
		runDirInfo, err := os.Stat(runDir)
		if err != nil {
			return false
		}
		if runDirInfo.ModTime().UnixNano() != e.RunDirModTime {
			return false
		}

		// Validate status file metadata.
		statusPath := filepath.Join(runDir, e.LatestAttemptDir, statusFile)
		info, err := os.Stat(statusPath)
		if err != nil {
			return false
		}
		if info.Size() != e.LatestStatusSize || info.ModTime().UnixNano() != e.LatestStatusModTime {
			return false
		}
	}

	return true
}

func writeIndex(dayDir string, entries []Entry) error {
	protoEntries := make([]*indexv1.DAGRunIndexEntry, 0, len(entries))
	for _, e := range entries {
		protoEntries = append(protoEntries, &indexv1.DAGRunIndexEntry{
			DagRunDir:            e.DagRunDir,
			DagRunId:             e.DagRunID,
			LatestAttemptDir:     e.LatestAttemptDir,
			LatestStatusSize:     e.latestStatusSize,
			LatestStatusModTime:  e.latestStatusModTime,
			RunDirModTime:        e.runDirModTime,
			Status:               int32(e.Status), //nolint:gosec
			StartedAt:            e.StartedAtUnix,
			FinishedAt:           e.FinishedAtUnix,
			Labels:               e.Labels,
			Name:                 e.Name,
			WorkerId:             e.WorkerID,
			Params:               e.Params,
			QueuedAt:             e.QueuedAt,
			ScheduleTime:         e.ScheduleTime,
			TriggerType:          int32(e.TriggerType), //nolint:gosec
			TriggerActor:         e.TriggerActor,
			CreatedAt:            e.CreatedAt,
			AttemptId:            e.AttemptID,
			AutoRetryCount:       int32(min(e.AutoRetryCount, math.MaxInt32)), //nolint:gosec
			ParentDagRunName:     e.ParentName,
			ParentDagRunId:       e.ParentID,
			AutoRetryLimit:       int32(min(e.AutoRetryLimit, math.MaxInt32)), //nolint:gosec
			AutoRetryInterval:    int64(e.AutoRetryInterval),
			AutoRetryBackoff:     e.AutoRetryBackoff,
			AutoRetryMaxInterval: int64(e.AutoRetryMaxInterval),
			ProcGroup:            e.ProcGroup,
			DefinitionId:         e.DefinitionID,
			BackfillId:           e.BackfillID,
			RetryDisabled:        e.RetryDisabled,
			DatesJson:            encodeDates(e.Dates),
			ArchiveDir:           e.ArchiveDir,
		})
	}

	idx := &indexv1.DAGRunIndex{
		Version:     IndexVersion,
		BuiltAtUnix: time.Now().Unix(),
		Entries:     protoEntries,
	}

	data, err := proto.Marshal(idx)
	if err != nil {
		return fmt.Errorf("failed to marshal DAG run index: %w", err)
	}

	return fileutil.WriteFileAtomic(filepath.Join(dayDir, IndexFileName), data, 0600)
}

func protoToEntries(protoEntries []*indexv1.DAGRunIndexEntry) []Entry {
	entries := make([]Entry, len(protoEntries))
	for i, pe := range protoEntries {
		entries[i] = protoToEntry(pe)
	}
	return entries
}

func protoToEntry(pe *indexv1.DAGRunIndexEntry) Entry {
	return Entry{
		DagRunDir:            pe.DagRunDir,
		DagRunID:             pe.DagRunId,
		LatestAttemptDir:     pe.LatestAttemptDir,
		Status:               ir.Status(pe.Status),
		StartedAtUnix:        pe.StartedAt,
		FinishedAtUnix:       pe.FinishedAt,
		Labels:               pe.Labels,
		Name:                 pe.Name,
		WorkerID:             pe.WorkerId,
		Params:               pe.Params,
		QueuedAt:             pe.QueuedAt,
		ScheduleTime:         pe.ScheduleTime,
		TriggerType:          ir.TriggerType(pe.TriggerType),
		TriggerActor:         pe.TriggerActor,
		CreatedAt:            pe.CreatedAt,
		AttemptID:            pe.AttemptId,
		AutoRetryCount:       int(pe.AutoRetryCount),
		ParentName:           pe.ParentDagRunName,
		ParentID:             pe.ParentDagRunId,
		AutoRetryLimit:       int(pe.AutoRetryLimit),
		AutoRetryInterval:    time.Duration(pe.AutoRetryInterval),
		AutoRetryBackoff:     pe.AutoRetryBackoff,
		AutoRetryMaxInterval: time.Duration(pe.AutoRetryMaxInterval),
		ProcGroup:            pe.ProcGroup,
		DefinitionID:         pe.DefinitionId,
		BackfillID:           pe.BackfillId,
		RetryDisabled:        pe.RetryDisabled,
		Dates:                decodeDates(pe.DatesJson),
		ArchiveDir:           pe.ArchiveDir,
		latestStatusSize:     pe.LatestStatusSize,
		latestStatusModTime:  pe.LatestStatusModTime,
		runDirModTime:        pe.RunDirModTime,
	}
}

func filterDAGRunDirs(entries []os.DirEntry) []os.DirEntry {
	var result []os.DirEntry
	for _, e := range entries {
		if e.IsDir() && strings.HasPrefix(e.Name(), dagRunDirPrefix) {
			result = append(result, e)
		}
	}
	return result
}

func findLatestAttempt(runDir string) (string, error) {
	entries, err := os.ReadDir(runDir)
	if err != nil {
		return "", err
	}

	var attemptDirs []string
	for _, e := range entries {
		name := e.Name()
		// Skip hidden (dequeued) attempts.
		if strings.HasPrefix(name, ".") {
			continue
		}
		if e.IsDir() && isAttemptDirName(name) {
			attemptDirs = append(attemptDirs, name)
		}
	}

	if len(attemptDirs) == 0 {
		return "", nil
	}

	// Sort current-format attempts before legacy attempts.
	sort.Slice(attemptDirs, func(i, j int) bool {
		return attemptDirNewer(attemptDirs[i], attemptDirs[j])
	})
	return attemptDirs[0], nil
}

func isAttemptDirName(name string) bool {
	return reAttemptDir.MatchString(strings.TrimPrefix(name, "."))
}

func attemptDirNewer(a, b string) bool {
	a = strings.TrimPrefix(a, ".")
	b = strings.TrimPrefix(b, ".")
	if aCurrent, bCurrent := strings.HasPrefix(a, attemptDirPrefix), strings.HasPrefix(b, attemptDirPrefix); aCurrent != bCurrent {
		return aCurrent
	}
	return a > b
}

func parseDagRunID(dirName string) string {
	matches := reDAGRunDir.FindStringSubmatch(dirName)
	if len(matches) < 3 {
		return ""
	}
	return matches[2]
}

func parseTimeToUnix(s string) int64 {
	t, err := stringutil.ParseTime(s)
	if err != nil || t.IsZero() {
		return 0
	}
	return t.Unix()
}

// parseStatusFile returns the newest status in the status file.
func parseStatusFile(filePath string) (*ir.DAGRunStatus, error) {
	f, err := fileutil.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer func() {
		_ = f.Close()
	}()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	latest, err := statusfile.ReadLatest(context.Background(), f, info.Size())
	if errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("no valid status found in %s", filePath)
	}
	if err != nil {
		return nil, err
	}
	return latest.Status, nil
}

// encodeDates writes a run's dates for the index, or nothing when it has
// none.
func encodeDates(dates []ir.DateValue) string {
	if len(dates) == 0 {
		return ""
	}
	data, err := json.Marshal(dates)
	if err != nil {
		return ""
	}
	return string(data)
}

// decodeDates reads a run's dates from the index. An entry written before
// the index kept dates has none, as its run recorded none.
func decodeDates(data string) []ir.DateValue {
	if data == "" {
		return nil
	}
	var dates []ir.DateValue
	if err := json.Unmarshal([]byte(data), &dates); err != nil {
		return nil
	}
	return dates
}
