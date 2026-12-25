// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package dagrun

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/cmn/logpath"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	"github.com/dagucloud/dagu/v2/internal/persis/file/runpath"
)

// Error definitions for directory structure validation
var (
	ErrInvalidDAGRunsDir = errors.New("invalid dag-runs directory name")
)

const (
	// SubDAGRunsDir is the name of the directory where status files for sub dag-runs are stored.
	SubDAGRunsDir = "sub"

	// LegacySubDAGRunsDir is the previous directory where status files for sub dag-runs were stored.
	LegacySubDAGRunsDir = "children"

	// LegacySubDAGRunDirPrefix is the previous prefix for sub dag-run directories.
	LegacySubDAGRunDirPrefix = "child_"

	// DAGRunDirPrefix is the prefix for dag-run directories.
	DAGRunDirPrefix = "dag-run_"

	// AttemptDirPrefix is the prefix for attempt directories.
	AttemptDirPrefix = "a_"

	// LegacyAttemptDirPrefix is the previous prefix for attempt directories.
	LegacyAttemptDirPrefix = "attempt_"

	// SubDAGWorkDirPrefix is the prefix for sub dag-run working directories.
	SubDAGWorkDirPrefix = "w_"
)

// JSONLStatusFile is the name of the status file for each dag-run.
// It contains the status of the dag-run in JSON Lines format.
// While running the dag-run, new lines are appended to this file on each status update.
// After finishing the run, this file will be compacted into a single JSON line file.
const JSONLStatusFile = "status.jsonl"

// DAGRunSummary holds pre-loaded summary data from a day index.
// When non-nil, it allows filtering and constructing list responses
// without reading status.jsonl.
type DAGRunSummary struct {
	LatestAttemptDir     string
	Status               ir.Status
	StartedAtUnix        int64
	FinishedAtUnix       int64
	Labels               []string
	Name                 string
	DagRunID             string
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
}

// DAGRun represents a dag-run with its associated timestamp and run ID.
type DAGRun struct {
	baseDir     string         // Base directory path for this run
	artifactDir string         // Trusted root for artifact cleanup
	paths       runpath.Mapper // How the run's records store their paths
	timestamp   time.Time      // Timestamp when the run was created
	dagRunID    string         // Unique identifier for the dag-run
	summary     *DAGRunSummary // Optional pre-loaded summary from index

	// retryMarkers is where status writes mark the run when it may be retried.
	retryMarkers retryMarkers
}

// NewDAGRun creates a new Run instance from a directory path.
// It parses the directory name to extract the timestamp and dag-run ID.
func NewDAGRun(dir string) (*DAGRun, error) {
	return newDAGRun(dir, "", runpath.Mapper{})
}

func newDAGRun(dir, artifactDir string, paths runpath.Mapper) (*DAGRun, error) {
	// Determine if the run is a sub dag-run or a regular dag-run.
	parentDir := filepath.Dir(dir)
	if dagRunID, ok := subDAGRunIDFromDir(filepath.Base(parentDir), filepath.Base(dir)); ok {
		return &DAGRun{
			baseDir:     dir,
			artifactDir: artifactDir,
			paths:       paths,
			dagRunID:    dagRunID,
		}, nil
	}

	matches := reDAGRunDir.FindStringSubmatch(filepath.Base(dir))
	if len(matches) != 3 {
		return nil, ErrInvalidDAGRunsDir
	}
	ts, err := parseDAGRunTimestamp(matches[1])
	if err != nil {
		return nil, err
	}
	return &DAGRun{
		baseDir:     dir,
		artifactDir: artifactDir,
		paths:       paths,
		timestamp:   ts,
		dagRunID:    matches[2],
	}, nil
}

// CreateAttempt creates a new Attempt for the dag-run with the given timestamp.
// It creates a new Attempt directory and initializes a record within it.
// If attemptID is provided, it uses that ID instead of generating a new one.
func (dr DAGRun) CreateAttempt(_ context.Context, ts persis.TimeInUTC, cache *fileutil.Cache[*ir.DAGRunStatus], attemptID string) (*Attempt, error) {
	if strings.ContainsAny(attemptID, `/\`) {
		return nil, fmt.Errorf("invalid attempt ID %q: must not contain a path separator", attemptID)
	}
	attID := attemptID
	if attID == "" {
		var err error
		attID, err = dagrun.NewAttemptID()
		if err != nil {
			return nil, err
		}
	}
	dir := filepath.Join(dr.baseDir, attemptDirName(ts, attID))
	// Error if the directory already exists
	if _, err := os.Stat(dir); err == nil {
		return nil, fmt.Errorf("run directory already exists: %s", dir)
	}
	if err := fileutil.MkdirAllDurable(dir, 0750); err != nil {
		return nil, fmt.Errorf("failed to create the run directory: %w", err)
	}
	return NewAttempt(filepath.Join(dir, JSONLStatusFile), cache, dr.attemptOptions()...)
}

// CreateSubDAGRun creates a new sub dag-run with the given timestamp and dag-run ID.
func (dr DAGRun) CreateSubDAGRun(_ context.Context, dagRunID string) (*DAGRun, error) {
	if err := ir.ValidateDAGRunID(dagRunID); err != nil {
		return nil, fmt.Errorf("invalid sub dag-run ID: %w", err)
	}
	dir := filepath.Join(dr.baseDir, SubDAGRunsDir, dagRunID)
	if err := fileutil.MkdirAllDurable(dir, 0750); err != nil {
		return nil, fmt.Errorf("failed to create sub dag-run directory: %w", err)
	}
	return newDAGRun(dir, dr.artifactDir, dr.paths)
}

// FindSubDAGRun searches for a sub dag-run by its run ID.
func (dr DAGRun) FindSubDAGRun(_ context.Context, dagRunID string) (*DAGRun, error) {
	if err := ir.ValidateDAGRunID(dagRunID); err != nil {
		return nil, fmt.Errorf("invalid sub dag-run ID: %w", err)
	}
	for _, dir := range []string{
		filepath.Join(dr.baseDir, SubDAGRunsDir, dagRunID),
		filepath.Join(dr.baseDir, LegacySubDAGRunsDir, LegacySubDAGRunDirPrefix+dagRunID),
	} {
		info, err := fileutil.Stat(dir)
		if err == nil && info.IsDir() {
			return newDAGRun(dir, dr.artifactDir, dr.paths)
		}
		if err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("failed to read sub dag-run %s: %w", dir, err)
		}
	}
	return nil, fmt.Errorf("no matching sub dag-run found for ID %s: %w", dagRunID, dagrun.ErrDAGRunIDNotFound)
}

func (dr DAGRun) ListSubDAGRuns(ctx context.Context) ([]*DAGRun, error) {
	var dagRuns []*DAGRun
	seen := make(map[string]struct{})
	for _, dirName := range []string{SubDAGRunsDir, LegacySubDAGRunsDir} {
		subDir := filepath.Join(dr.baseDir, dirName)
		entries, err := os.ReadDir(subDir)
		if err != nil {
			if os.IsNotExist(err) {
				continue
			}
			return nil, fmt.Errorf("failed to read sub dag-runs directory: %w", err)
		}

		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			dagRunID, ok := subDAGRunIDFromDir(dirName, entry.Name())
			if !ok {
				continue
			}
			if _, ok := seen[dagRunID]; ok {
				continue
			}

			subDAGRun, err := newDAGRun(filepath.Join(subDir, entry.Name()), dr.artifactDir, dr.paths)
			if err != nil {
				logger.Error(ctx, "Failed to read sub dag-run data",
					tag.Error(err),
					tag.RunID(dr.dagRunID),
					tag.Dir(entry.Name()))
				continue
			}
			seen[dagRunID] = struct{}{}
			dagRuns = append(dagRuns, subDAGRun)
		}
	}
	return dagRuns, nil
}

// LatestAttempt returns the most recent Attempt for the dag-run.
// It searches through all run directories and returns the first valid Attempt found.
// It skips hidden attempts (dequeued ones).
func (dr DAGRun) LatestAttempt(ctx context.Context, cache *fileutil.Cache[*ir.DAGRunStatus]) (*Attempt, error) {
	attDirs, err := dr.listAttemptDirs()
	if err != nil {
		return nil, fmt.Errorf("failed to list run directories: %w", err)
	}
	return dr.latestAttemptIn(ctx, attDirs, cache)
}

// latestAttemptIn returns the newest visible attempt with a status among
// attDirs, which lists the run's attempt directories newest first.
func (dr DAGRun) latestAttemptIn(ctx context.Context, attDirs []string, cache *fileutil.Cache[*ir.DAGRunStatus]) (*Attempt, error) {
	// Return the first valid run
	for _, attDir := range attDirs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		att, err := NewAttempt(filepath.Join(dr.baseDir, attDir, JSONLStatusFile), cache, dr.attemptOptions()...)
		if err != nil {
			logger.Error(ctx, "Failed to read a run data", tag.Error(err))
			continue
		}
		if att.Hidden() {
			continue
		}
		if att.Exists() {
			return att, nil
		}
	}
	return nil, dagrun.ErrNoStatusData
}

// listAttempts returns the run's visible attempts, newest first, including
// attempts that hold no status yet.
func (dr DAGRun) listAttempts(ctx context.Context, cache *fileutil.Cache[*ir.DAGRunStatus]) ([]dagrun.Attempt, error) {
	attDirs, err := dr.listAttemptDirs()
	if err != nil {
		return nil, fmt.Errorf("failed to list run directories: %w", err)
	}
	attempts := make([]dagrun.Attempt, 0, len(attDirs))
	for _, attDir := range attDirs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		att, err := NewAttempt(filepath.Join(dr.baseDir, attDir, JSONLStatusFile), cache, dr.attemptOptions()...)
		if err != nil {
			logger.Error(ctx, "Failed to read a run data", tag.Error(err))
			continue
		}
		if att.Hidden() {
			continue
		}
		attempts = append(attempts, att)
	}
	return attempts, nil
}

// ensureAttemptIDFree refuses the request's attempt ID when it asks for a
// unique one and an attempt of the run, hidden or not, already holds it. An
// attempt whose status was never written does not hold its ID, so a retry
// after that failure can create the attempt again.
func (dr DAGRun) ensureAttemptIDFree(req persis.DAGRunCreateAttemptRequest) error {
	if !req.UniqueAttemptID || req.AttemptID == "" {
		return nil
	}
	attDirs, err := dr.listAttemptDirs()
	if err != nil {
		return fmt.Errorf("failed to list attempts: %w", err)
	}
	for _, attDir := range attDirs {
		id, ok := attemptIDFromDir(attDir)
		if ok && id == req.AttemptID && statusFileExists(filepath.Join(dr.baseDir, attDir, JSONLStatusFile)) {
			return fmt.Errorf("%w: %s", dagrun.ErrAttemptIDExists, req.AttemptID)
		}
	}
	return nil
}

// newestAttemptID returns the ID of the newest visible attempt, including an
// attempt that has no status file yet.
func (dr DAGRun) newestAttemptID() (string, error) {
	attDirs, err := dr.listAttemptDirs()
	if err != nil {
		return "", err
	}
	for _, attDir := range attDirs {
		if strings.HasPrefix(attDir, ".") {
			continue
		}
		if id, ok := attemptIDFromDir(attDir); ok {
			return id, nil
		}
	}
	return "", nil
}

// AttemptByDir constructs an Attempt directly from a known attempt directory name,
// skipping the directory listing and sorting done by LatestAttempt.
func (dr DAGRun) AttemptByDir(attemptDir string, cache *fileutil.Cache[*ir.DAGRunStatus]) (*Attempt, error) {
	return NewAttempt(filepath.Join(dr.baseDir, attemptDir, JSONLStatusFile), cache, dr.attemptOptions()...)
}

// attemptOptions returns the options of the run's attempts.
func (dr DAGRun) attemptOptions() []AttemptOption {
	return []AttemptOption{WithArtifactRoot(dr.artifactDir), withRunPaths(dr.paths), withRetryMarkers(dr.retryMarkers)}
}

// Remove deletes the entire dag-run directory, all its contents and its
// retry marker.
func (dr DAGRun) Remove(ctx context.Context) error {
	if err := dr.removeLogFiles(ctx); err != nil {
		logger.Error(ctx, "Failed to remove log files",
			tag.Error(err),
			tag.RunID(dr.dagRunID))
	}
	// The marker goes before the run, so that a crash leaves no marker
	// without its run, and again after it, for a write that marked the run
	// during the removal.
	dr.unmarkRetry(ctx)
	if err := fileutil.RemoveAll(dr.baseDir); err != nil {
		return err
	}
	dr.unmarkRetry(ctx)
	return nil
}

// unmarkRetry removes the run's retry marker. A failure is only logged: the
// run goes either way, and a scan of the markers removes a marker whose run
// is gone.
func (dr DAGRun) unmarkRetry(ctx context.Context) {
	if err := dr.retryMarkers.unmark(dr.baseDir); err != nil {
		logger.Warn(ctx, "Failed to remove retry marker", tag.Error(err), tag.RunID(dr.dagRunID))
	}
}

// removeLogFiles removes all log files associated with the dag-run and its sub dag-runs.
func (dr DAGRun) removeLogFiles(ctx context.Context) error {
	deleteFiles, workerRunDirs, err := dr.listLogFiles(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to list log files to remove",
			tag.Error(err),
			tag.RunID(dr.dagRunID))
	}
	artifactDirs, err := dr.listArtifactDirs(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to list artifact directories to remove",
			tag.Error(err),
			tag.RunID(dr.dagRunID))
	}

	children, err := dr.ListSubDAGRuns(ctx)
	if err != nil {
		logger.Error(ctx, "Failed to list sub dag-runs",
			tag.Error(err),
			tag.RunID(dr.dagRunID))
	}
	for _, child := range children {
		subLogFiles, subWorkerRunDirs, err := child.listLogFiles(ctx)
		if err != nil {
			logger.Error(ctx, "Failed to list log files for sub dag-run",
				tag.Error(err),
				tag.RunID(child.dagRunID))
		}
		deleteFiles = append(deleteFiles, subLogFiles...)
		workerRunDirs = append(workerRunDirs, subWorkerRunDirs...)
		subArtifactDirs, err := child.listArtifactDirs(ctx)
		if err != nil {
			logger.Error(ctx, "Failed to list artifact directories for sub dag-run",
				tag.Error(err),
				tag.RunID(child.dagRunID))
		}
		artifactDirs = append(artifactDirs, subArtifactDirs...)
	}

	parentDirs := make(map[string]struct{})
	uniqueArtifactDirs := make(map[string]struct{})
	for _, dir := range artifactDirs {
		if dir == "" {
			continue
		}
		uniqueArtifactDirs[dir] = struct{}{}
	}

	// Remove all log files.
	for file := range uniquePaths(deleteFiles) {
		if err := fileutil.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			logger.Error(ctx, "Failed to remove log file",
				tag.Error(err),
				tag.RunID(dr.dagRunID),
				tag.File(file))
		}
		parentDirs[filepath.Dir(file)] = struct{}{}
	}
	// Foreach body logs, the records of node runs, and the output of failed
	// repeat checks are not recorded in the status; they live in fixed
	// directories beside the step's own log files.
	for dir := range parentDirs {
		for _, name := range []string{logpath.ForeachLogDirName, logpath.NodeRunsDirName, logpath.RepeatCheckDirName} {
			stepDir := filepath.Join(dir, name)
			if err := fileutil.RemoveAll(stepDir); err != nil {
				logger.Error(ctx, "Failed to remove step log directory",
					tag.Error(err),
					tag.RunID(dr.dagRunID),
					tag.Dir(stepDir))
			}
		}
	}
	// A worker run's directory holds only its attempt log directories, so it
	// is pruned with them and never searched for step directories.
	for _, dir := range workerRunDirs {
		parentDirs[dir] = struct{}{}
	}
	for dir := range uniqueArtifactDirs {
		// The index record always lives in the trusted root, even when the DAG
		// relocated its artifacts elsewhere, so it is removed independently of
		// whether the directory it describes can be.
		dr.removeArtifactRecord(ctx, dir, parentDirs)

		validDir, ok := dr.validatedArtifactDir(dir)
		if !ok {
			logger.Warn(ctx, "Skipping artifact directory outside trusted artifact root",
				tag.Dir(dir),
				tag.RunID(dr.dagRunID),
			)
			continue
		}
		if err := fileutil.RemoveAll(validDir); err != nil {
			logger.Error(ctx, "Failed to remove artifact directory",
				tag.Error(err),
				tag.RunID(dr.dagRunID),
				tag.Dir(validDir))
			continue
		}
		dr.collectArtifactAncestors(validDir, parentDirs)
	}

	// Remove deepest directories first so their ancestors can become empty.
	dirs := make([]string, 0, len(parentDirs))
	for p := range parentDirs {
		dirs = append(dirs, p)
	}
	sort.Slice(dirs, func(i, j int) bool {
		return len(dirs[i]) > len(dirs[j])
	})
	for _, p := range dirs {
		_ = fileutil.Remove(p)
	}

	return nil
}

// removeArtifactRecord deletes a run's entry from the artifact index so a
// deleted run stops appearing in artifact listings.
func (dr DAGRun) removeArtifactRecord(ctx context.Context, artifactDir string, parentDirs map[string]struct{}) {
	metaPath, ok := artifactpath.MetaPath(dr.artifactDir, artifactDir)
	if !ok {
		return
	}
	validMeta, ok := dr.validatedArtifactDir(metaPath)
	if !ok {
		return
	}
	if err := fileutil.Remove(validMeta); err != nil && !errors.Is(err, os.ErrNotExist) {
		logger.Error(ctx, "Failed to remove artifact index record",
			tag.Error(err),
			tag.RunID(dr.dagRunID),
			tag.File(validMeta))
		return
	}
	dr.collectArtifactAncestors(validMeta, parentDirs)
}

// collectArtifactAncestors records every directory between path and the
// artifact root so the prune below can drop date directories that a removal
// left empty.
func (dr DAGRun) collectArtifactAncestors(path string, into map[string]struct{}) {
	for {
		parent := filepath.Dir(path)
		if parent == path {
			return
		}
		valid, ok := dr.validatedArtifactDir(parent)
		if !ok {
			return
		}
		into[valid] = struct{}{}
		path = parent
	}
}

func uniquePaths(paths []string) map[string]struct{} {
	unique := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		if path != "" {
			unique[path] = struct{}{}
		}
	}
	return unique
}

// listAttemptDirs lists all attempt directories including hidden ones.
func (dr DAGRun) listAttemptDirs() ([]string, error) {
	entries, err := fileutil.ReadDir(dr.baseDir)
	// If the directory does not exist, return nil
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	var dirs []string
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if IsAttemptDirName(entry.Name()) {
			dirs = append(dirs, entry.Name())
		}
	}

	// Sort current-format attempts before legacy attempts.
	sort.Slice(dirs, func(i, j int) bool {
		return attemptDirNewer(dirs[i], dirs[j])
	})
	return dirs, nil
}

// listLogFiles lists all log files associated with the dag-run, and the run
// directories in which a coordinator keeps the logs of its attempts that ran
// on a worker.
func (dr DAGRun) listLogFiles(ctx context.Context) ([]string, []string, error) {
	attDirs, err := dr.listAttemptDirs()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to list attempt directories: %w", err)
	}

	var logFiles, nodeLogs, logDirs, workerRunDirs []string
	for _, attDir := range attDirs {
		attempt, err := NewAttempt(filepath.Join(dr.baseDir, attDir, JSONLStatusFile), nil, withRunPaths(dr.paths))
		if err != nil {
			logger.Error(ctx, "Failed to read attempt data",
				tag.Error(err),
				tag.RunID(dr.dagRunID),
				tag.Dir(attDir))
			continue
		}
		if !attempt.Exists() {
			continue
		}
		status, err := attempt.ReadStatus(ctx)
		if err != nil {
			logger.Error(ctx, "Failed to read status for attempt",
				tag.Error(err),
				tag.RunID(dr.dagRunID),
				tag.AttemptID(attempt.ID()))
			continue
		}
		logFiles = append(logFiles, status.Log)
		if status.Log != "" {
			logDirs = append(logDirs, filepath.Dir(status.Log))
			if dir, ok := workerRunLogDir(status); ok {
				workerRunDirs = append(workerRunDirs, dir)
			}
		}
		for _, n := range status.NodesInRunOrder() {
			if n == nil {
				continue
			}
			nodeLogs = append(nodeLogs, n.Stdout, n.Stderr)
			if n.Stdout != "" {
				// The stream file of an agent.run step, when it has one.
				nodeLogs = append(nodeLogs, n.Stdout+logpath.AgentStreamSuffix)
			}
		}
	}
	// A step skipped in a run seeded from another run names the logs of that
	// run, which stay with it. The logs of the run's own attempts lie in the
	// directories of their scheduler logs.
	for _, file := range nodeLogs {
		if slices.ContainsFunc(logDirs, func(dir string) bool { return pathWithin(file, dir) }) {
			logFiles = append(logFiles, file)
		}
	}

	return logFiles, workerRunDirs, nil
}

// pathWithin reports whether path lies inside dir.
func pathWithin(path, dir string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// workerRunLogDir returns the run directory of a scheduler log a coordinator
// stored for an attempt that ran on a worker, <run>/<attempt>/<file>, and
// reports whether status names such a log. Sub-DAG runs share the directory
// of their root run.
func workerRunLogDir(status *ir.DAGRunStatus) (string, bool) {
	runID := status.Root.ID
	if runID == "" {
		runID = status.DAGRunID
	}
	attemptDir := filepath.Dir(status.Log)
	runDir := filepath.Dir(attemptDir)
	if filepath.Base(attemptDir) != fileutil.SafeKey(status.AttemptID) || filepath.Base(runDir) != fileutil.SafeKey(runID) {
		return "", false
	}
	return runDir, true
}

func (dr DAGRun) listArtifactDirs(ctx context.Context) ([]string, error) {
	attDirs, err := dr.listAttemptDirs()
	if err != nil {
		return nil, fmt.Errorf("failed to list attempt directories: %w", err)
	}

	var artifactDirs []string
	for _, attDir := range attDirs {
		attempt, err := NewAttempt(filepath.Join(dr.baseDir, attDir, JSONLStatusFile), nil, withRunPaths(dr.paths))
		if err != nil {
			logger.Error(ctx, "Failed to read attempt data",
				tag.Error(err),
				tag.RunID(dr.dagRunID),
				tag.Dir(attDir))
			continue
		}
		if !attempt.Exists() {
			continue
		}
		status, err := attempt.ReadStatus(ctx)
		if err != nil {
			logger.Error(ctx, "Failed to read status for attempt",
				tag.Error(err),
				tag.RunID(dr.dagRunID),
				tag.AttemptID(attempt.ID()))
			continue
		}
		// Reported as recorded. Removal applies the trusted-root check itself,
		// because a directory it must not delete can still have an index
		// record that it must.
		if status.ArchiveDir != "" {
			artifactDirs = append(artifactDirs, status.ArchiveDir)
		}
	}

	return artifactDirs, nil
}

func (dr DAGRun) validatedArtifactDir(dir string) (string, bool) {
	dir = strings.TrimSpace(dir)
	if dir == "" || dr.artifactDir == "" {
		return "", false
	}

	cleanDir, err := filepath.Abs(filepath.Clean(dir))
	if err != nil {
		return "", false
	}
	cleanRoot, err := filepath.Abs(filepath.Clean(dr.artifactDir))
	if err != nil {
		return "", false
	}
	rel, err := filepath.Rel(cleanRoot, cleanDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", false
	}
	return cleanDir, true
}

var reDAGRunDir = regexp.MustCompile(`^` + DAGRunDirPrefix + `(\d{8}_\d{6}Z)_(.*)$`)
var reAttemptDir = regexp.MustCompile(`^(?:` + regexp.QuoteMeta(AttemptDirPrefix) + `|` + regexp.QuoteMeta(LegacyAttemptDirPrefix) + `)(\d{8}_\d{6}_\d{3}Z)_(.*)$`)

func attemptDirName(ts persis.TimeInUTC, attemptID string) string {
	return AttemptDirPrefix + formatAttemptTimestamp(ts) + "_" + attemptID
}

func attemptIDFromDir(name string) (string, bool) {
	matches := reAttemptDir.FindStringSubmatch(strings.TrimPrefix(name, "."))
	if len(matches) != 3 {
		return "", false
	}
	return matches[2], true
}

func IsAttemptDirName(name string) bool {
	_, ok := attemptIDFromDir(name)
	return ok
}

func attemptDirNewer(a, b string) bool {
	a = strings.TrimPrefix(a, ".")
	b = strings.TrimPrefix(b, ".")
	if aCurrent, bCurrent := strings.HasPrefix(a, AttemptDirPrefix), strings.HasPrefix(b, AttemptDirPrefix); aCurrent != bCurrent {
		return aCurrent
	}
	return a > b
}

func attemptDirOlder(a, b string) bool {
	return attemptDirNewer(b, a)
}

func subDAGRunIDFromDir(parentDirName, dirName string) (string, bool) {
	switch parentDirName {
	case SubDAGRunsDir:
		if dirName == "" || strings.HasPrefix(dirName, ".") {
			return "", false
		}
		return dirName, true
	case LegacySubDAGRunsDir:
		dagRunID, ok := strings.CutPrefix(dirName, LegacySubDAGRunDirPrefix)
		return dagRunID, ok && dagRunID != ""
	default:
		return "", false
	}
}

// formatDAGRunTimestamp formats a UTC timestamp without milliseconds.
// The format is "YYYYMMDD_HHMMSSZ".
// This is used for generating 'run' directory names.
func formatDAGRunTimestamp(t persis.TimeInUTC) string {
	return t.Format(dateTimeFormatUTC)
}

// parseDAGRunTimestamp converts a timestamp string from a filename into a time.Time.
// The timestamp format is expected to match dateTimeFormatUTC.
func parseDAGRunTimestamp(s string) (time.Time, error) {
	t, err := time.Parse(dateTimeFormatUTC, s)
	if err != nil {
		return time.Time{}, fmt.Errorf("failed to parse UTC timestamp %s: %w", s, err)
	}
	return t, nil
}

// dateTimeFormatUTC is the format for run timestamps.
const dateTimeFormatUTC = "20060102_150405Z"

// formatAttemptTimestamp formats a UTC timestamp with milliseconds.
// The format is "YYYYMMDD_HHMMSS_mmmZ" where "mmm" is the milliseconds part.
func formatAttemptTimestamp(t persis.TimeInUTC) string {
	const format = "20060102_150405"
	mill := t.UnixMilli()
	return t.Format(format) + "_" + fmt.Sprintf("%03d", mill%1000) + "Z"
}
