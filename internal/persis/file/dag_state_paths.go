// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v3/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/dagrun"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/persis"
	fileartifact "github.com/dagucloud/dagu/v3/internal/persis/file/artifact"
	"github.com/dagucloud/dagu/v3/internal/persis/file/dag/dagindex"
	filedagrun "github.com/dagucloud/dagu/v3/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v3/internal/persis/file/dagrun/dagrunindex"
	"github.com/dagucloud/dagu/v3/internal/persis/file/runpath"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
)

// DAGStatePath is a file or directory that holds state of one DAG in the
// stores of one namespace, and the path where the stores of another namespace
// keep it.
type DAGStatePath struct {
	From string
	To   string
}

// DAGStateKeys names the state that one DAG name keys.
type DAGStateKeys struct {
	// Name is the DAG's name, which keys its runs, logs, artifacts, DAG
	// state, slot index, and own queue.
	Name string
	// OwnQueue reports that the DAG's runs queue in the queue of its own
	// name, which no other DAG uses.
	OwnQueue bool
	// Others names every other DAG, so a directory that a released version
	// named for one of them as well is left where it is.
	Others []string
	// SharedRuns reports that the runs of the DAG's run directories do not
	// all go where its state goes, as when they hold another DAG's runs too.
	// Its runs, and their logs, artifacts, queue items, and work
	// directories, are then left out, for DAGRunPaths to place run by run.
	SharedRuns bool
}

// rootEntry is a path relative to a store directory.
type rootEntry struct {
	root *DAGStatePath
	rel  string
}

// legacyArtifactDirPattern matches the year directories of the artifacts
// kept by date, which no DAG's directory of artifacts is.
var legacyArtifactDirPattern = regexp.MustCompile(`^[0-9]{4}$`)

// DAGStatePaths returns each file and directory that holds state that the
// DAG name of keys keys in the stores on from, paired with where the stores
// on to keep it: its runs, ephemeral runs, run work directories, logs,
// artifacts, queue, the DAG state it keeps for itself and for its sub-DAG
// runs, and slot index. Both are a namespace's paths.
// A path that does not exist is left out. DAGFileStatePaths returns the
// state that a DAG's file name keys.
func DAGStatePaths(from, to config.NamespacePaths, keys DAGStateKeys) ([]DAGStatePath, error) {
	name := keys.Name
	roots := stateRoots(from, to)
	var entries []rootEntry
	if !keys.SharedRuns {
		entries = []rootEntry{
			{&roots.runs, filedagrun.DAGDirName(roots.runs.From, name)},
			{&roots.ephemeral, filedagrun.DAGDirName(roots.ephemeral.From, name)},
			{&roots.work, filedagrun.DAGDirName(roots.work.From, name)},
			{&roots.logs, fileutil.SafeKey(name)},
			{&roots.artifacts, fileutil.SafeKey(name)},
		}
	}
	entries = append(entries, rootEntry{&roots.slots, hex.EncodeToString([]byte(name))})
	if keys.OwnQueue && !keys.SharedRuns {
		entries = append(entries, rootEntry{&roots.queue, escapeSegment(name, true)})
	}
	// Released versions named a DAG's directory of logs, and of artifacts
	// before artifacts were kept by date, with SafeName, which other names
	// can share.
	if legacy, own := fileutil.LegacySafeName(name, keys.Others); own && legacy != fileutil.SafeKey(name) && !keys.SharedRuns {
		entries = append(entries, rootEntry{&roots.logs, legacy}, rootEntry{&roots.artifacts, legacy})
	}
	// The DAG state of the dag and root_dag scopes is kept by DAG name.
	for _, scope := range []dagrun.StateScope{dagrun.StateScopeDAG, dagrun.StateScopeRootDAG} {
		prefix := strings.TrimSuffix(store.DAGStateStoreIDPrefix(scope, name), "/")
		entries = append(entries, rootEntry{&roots.dagState, recordDirPath(strings.Split(prefix, "/")...)})
	}

	var paths []DAGStatePath
	for _, entry := range entries {
		// A year directory holds the artifacts kept by date.
		if entry.root == &roots.artifacts && legacyArtifactDirPattern.MatchString(entry.rel) {
			continue
		}
		if err := appendExisting(&paths, entry.root.From, entry.root.To, entry.rel); err != nil {
			return nil, err
		}
	}
	if keys.SharedRuns {
		return paths, nil
	}
	artifacts, err := datedArtifactPaths(from.ArtifactDir, to.ArtifactDir, name)
	if err != nil {
		return nil, err
	}
	return append(paths, artifacts...), nil
}

// DAGFileStatePaths returns each file that holds state that the file name
// fileName, without its extension, keys in the stores on from, paired with
// where the stores on to keep it: the DAG's suspend flag, DAG settings,
// scheduler record, and webhook. A file that does not exist is left out.
func DAGFileStatePaths(ctx context.Context, from, to config.NamespacePaths, fileName string) ([]DAGStatePath, error) {
	var paths []DAGStatePath
	if err := appendExisting(&paths, from.SuspendFlagsDir, to.SuspendFlagsDir, dagindex.SuspendFlagName(fileName)); err != nil {
		return nil, err
	}
	fromSpecs, toSpecs := namespaceCollectionSpecs(from), namespaceCollectionSpecs(to)
	records := []struct{ collection, id string }{
		{persis.CollectionDAGSettings, fileName},
		{persis.CollectionSchedulerState, persis.SchedulerDAGRecordID(fileName)},
		{persis.CollectionWebhookDAGClaims, fileName},
	}
	webhook, err := webhookIDOf(ctx, fromSpecs[persis.CollectionWebhookDAGClaims].dir, fileName)
	if err != nil {
		return nil, err
	}
	if webhook != "" {
		records = append(records, struct{ collection, id string }{persis.CollectionWebhooks, webhook})
	}
	for _, rec := range records {
		file, ok, err := NewCollection(fromSpecs[rec.collection].dir).recordFile(rec.id)
		if err != nil {
			return nil, err
		}
		if ok {
			paths = append(paths, DAGStatePath{From: file, To: filepath.Join(toSpecs[rec.collection].dir, idToRelPath(rec.id))})
		}
	}
	return paths, nil
}

// DAGRun is a run in a namespace's run store, as the store shows it: by the
// newest of its attempts that holds a status.
type DAGRun struct {
	// Dir is the run's directory.
	Dir    string
	ID     string
	Name   string
	Labels []string
}

// DAGRunMove is a run of one namespace's stores and the paths of the
// namespace it moves to.
type DAGRunMove struct {
	Run DAGRun
	To  config.NamespacePaths
}

// DAGRuns returns the runs in dir, a DAG's directory in the run store
// runsDir, that the store shows. It writes nothing.
func DAGRuns(ctx context.Context, runsDir, dir string) ([]DAGRun, error) {
	days, err := fileutil.GlobIn(filepath.Join(runsDir, dir), "dag-runs/[0-9][0-9][0-9][0-9]/[0-9][0-9]/[0-9][0-9]")
	if err != nil {
		return nil, err
	}
	var runs []DAGRun
	for _, day := range days {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		entries, err := fileutil.ReadDir(day)
		if err != nil {
			return nil, err
		}
		found, err := dagrunindex.ReadForDay(day, entries)
		if err != nil {
			return nil, err
		}
		indexed := make(map[string]bool, len(found))
		for _, entry := range found {
			indexed[entry.DagRunDir] = true
			runs = append(runs, DAGRun{
				Dir: filepath.Join(day, entry.DagRunDir), ID: entry.DagRunID, Name: entry.Name, Labels: entry.Labels,
			})
		}
		// The index has no entry for a run whose newest attempt holds no
		// status, as a retry killed before its first write, which the store
		// shows by an earlier attempt.
		for _, entry := range entries {
			if !entry.IsDir() || !strings.HasPrefix(entry.Name(), filedagrun.DAGRunDirPrefix) || indexed[entry.Name()] {
				continue
			}
			run, ok, err := shownRun(ctx, filepath.Join(day, entry.Name()))
			if err != nil {
				return nil, err
			}
			if ok {
				runs = append(runs, run)
			}
		}
	}
	return runs, nil
}

// shownRun returns the run in dir as the store shows it. ok is false for a
// run without a status that can be decoded. A failed read is an error, so
// that the next start reads the run again.
func shownRun(ctx context.Context, dir string) (run DAGRun, ok bool, err error) {
	dagRun, err := filedagrun.NewDAGRun(dir)
	if err != nil {
		return DAGRun{}, false, nil
	}
	attempt, err := dagRun.LatestAttempt(ctx, nil)
	if errors.Is(err, dagrun.ErrNoStatusData) {
		return DAGRun{}, false, nil
	}
	if err != nil {
		return DAGRun{}, false, err
	}
	status, err := attempt.ReadStatus(ctx)
	if err != nil {
		return DAGRun{}, false, readFailure(dir, err)
	}
	return DAGRun{Dir: dir, ID: status.DAGRunID, Name: status.Name, Labels: status.Labels}, true, nil
}

// readFailure returns err, an error reading the status of the run in dir,
// when it is a failed read, and nil when the status is missing or cannot be
// decoded.
func readFailure(dir string, err error) error {
	if errors.Is(err, filedagrun.ErrReadFailed) && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("read the status of %s: %w", dir, err)
	}
	return nil
}

// DAGRunPaths returns the state of each run of moves, runs of the stores on
// from, the default namespace's, paired with its place in the stores of the
// namespace it moves to: the run's directory, queue item, and work
// directory, and, in from's own directories, the logs of every attempt and
// the artifacts. A directory that holds the logs of other runs as well, as in
// an older layout, stays; the run's files in it move one by one.
func DAGRunPaths(ctx context.Context, cfg *config.Config, from config.NamespacePaths, moves []DAGRunMove) ([]DAGStatePath, error) {
	mapper := runpath.New(
		runpath.Dirs{Log: from.LogDir, Artifact: from.ArtifactDir},
		runpath.Dirs{Log: cfg.Paths.LogDir, Artifact: cfg.Paths.ArtifactDir},
		true,
	)
	// items holds, by queue, the names of its item files by run ID.
	items := make(map[string]map[string][]string)
	var paths []DAGStatePath
	seen := make(map[string]struct{})
	for _, mv := range moves {
		run, to := mv.Run, mv.To
		statuses, err := runStatuses(ctx, run.Dir)
		if err != nil {
			return nil, err
		}
		if len(statuses) == 0 {
			// A run without a readable attempt stays in from.
			continue
		}
		rel, err := filepath.Rel(from.DAGRunsDir, run.Dir)
		if err != nil {
			return nil, err
		}
		paths = append(paths, DAGStatePath{From: run.Dir, To: filepath.Join(to.DAGRunsDir, rel)})
		for _, status := range statuses {
			for _, log := range runLogs(status) {
				if err := appendRunLog(&paths, seen, from.LogDir, to.LogDir, mapper.ResolveLog(log), run); err != nil {
					return nil, err
				}
			}
			if status.ArchiveDir != "" {
				dir := mapper.ResolveArtifact(status.ArchiveDir)
				if err := appendWithin(&paths, seen, from.ArtifactDir, to.ArtifactDir, dir); err != nil {
					return nil, err
				}
				if meta, ok := artifactpath.MetaPath(from.ArtifactDir, dir); ok {
					if err := appendWithin(&paths, seen, from.ArtifactDir, to.ArtifactDir, meta); err != nil {
						return nil, err
					}
				}
			}
		}
		work := filedagrun.RunWorkDir(from.DAGRunWorkDir, run.Name, run.ID)
		if err := appendWithin(&paths, seen, from.DAGRunWorkDir, to.DAGRunWorkDir, work); err != nil {
			return nil, err
		}
		queue := escapeSegment(run.Name, true)
		if _, ok := items[queue]; !ok {
			if items[queue], err = queueItemsByRun(filepath.Join(queueDirOf(from), queue)); err != nil {
				return nil, err
			}
		}
		for _, item := range items[queue][run.ID] {
			paths = append(paths, DAGStatePath{
				From: filepath.Join(queueDirOf(from), queue, item),
				To:   filepath.Join(queueDirOf(to), queue, item),
			})
		}
	}
	return paths, nil
}

// queueItemPattern matches the file of a queue item, item_<priority>_<time>Z_<run ID>.json,
// and captures the run ID.
var queueItemPattern = regexp.MustCompile(`^item_[a-z]+_[0-9]{8}_[0-9]{6}_[0-9]{9}Z_(.+)\.json$`)

// queueItemsByRun returns the names of the item files in the queue
// directory dir, by the ID of each item's run.
func queueItemsByRun(dir string) (map[string][]string, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	items := make(map[string][]string)
	for _, entry := range entries {
		if match := queueItemPattern.FindStringSubmatch(entry.Name()); match != nil && !entry.IsDir() {
			items[match[1]] = append(items[match[1]], entry.Name())
		}
	}
	return items, nil
}

// queueDirOf returns the directory of the queues of the stores on p.
func queueDirOf(p config.NamespacePaths) string {
	return namespaceCollectionSpecs(p)[persis.CollectionQueue].dir
}

// runStatuses returns the status of each attempt of the run in runDir that
// holds one, the latest first. A failed read is an error, as for shownRun.
func runStatuses(ctx context.Context, runDir string) ([]*ir.DAGRunStatus, error) {
	run, err := filedagrun.NewDAGRun(runDir)
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(runDir)
	if err != nil {
		return nil, err
	}
	var statuses []*ir.DAGRunStatus
	for _, entry := range slices.Backward(entries) {
		if !entry.IsDir() || !filedagrun.IsAttemptDirName(entry.Name()) {
			continue
		}
		attempt, err := run.AttemptByDir(entry.Name(), nil)
		if err != nil {
			continue
		}
		status, err := attempt.ReadStatus(ctx)
		if err != nil {
			if err := readFailure(filepath.Join(runDir, entry.Name()), err); err != nil {
				return nil, err
			}
			continue
		}
		statuses = append(statuses, status)
	}
	return statuses, nil
}

// runLogs returns the log and step output paths that status records.
func runLogs(status *ir.DAGRunStatus) []string {
	logs := []string{status.Log}
	for _, node := range status.Nodes {
		if node != nil {
			logs = append(logs, node.Stdout, node.Stderr)
		}
	}
	return slices.DeleteFunc(logs, func(log string) bool { return log == "" })
}

// appendRunLog adds the directory of the logs of run that holds the log at
// path, .../<DAG>/<run>/ in fromDir, paired with its place in toDir. The
// DAG's directory may lie in a log directory the DAG set inside fromDir. A
// log in the directory of another run of the DAG, as that of a step that run
// took over from the run it retried, stays with that run. Any other log, as
// one kept directly in the DAG's directory, which other runs share, moves on
// its own.
func appendRunLog(paths *[]DAGStatePath, seen map[string]struct{}, fromDir, toDir, path string, run DAGRun) error {
	rel, err := filepath.Rel(fromDir, path)
	if err != nil {
		return nil
	}
	parts := strings.Split(rel, string(filepath.Separator))
	inDAGDir := false
	for i := 1; i < len(parts)-1; i++ {
		if !IsDAGDir(parts[i-1], run.Name) {
			continue
		}
		if strings.Contains(parts[i], run.ID) {
			return appendWithin(paths, seen, fromDir, toDir, filepath.Join(fromDir, filepath.Join(parts[:i+1]...)))
		}
		inDAGDir = true
	}
	if inDAGDir && !IsDAGDir(parts[len(parts)-2], run.Name) {
		return nil
	}
	return appendWithin(paths, seen, fromDir, toDir, path)
}

// IsDAGDir reports whether dir is a name under which a released version
// kept the logs or artifacts of the DAG called name.
func IsDAGDir(dir, name string) bool {
	legacy, _ := fileutil.LegacySafeName(name, nil)
	return dir == fileutil.SafeKey(name) || dir == legacy
}

// DAGStateRoots returns the directories of the stores on from that DAG
// state lies in, paired with those of the stores on to.
func DAGStateRoots(from, to config.NamespacePaths) []DAGStatePath {
	roots := stateRoots(from, to)
	return []DAGStatePath{
		roots.runs, roots.ephemeral, roots.work, roots.logs, roots.artifacts, roots.queue,
		roots.suspend, roots.slots, roots.dagState, roots.settings, roots.scheduler,
		roots.webhooks, roots.claims,
	}
}

// dagStateRoots holds the directories of the stores that DAG state lies
// in, each with its place in the stores of another namespace.
type dagStateRoots struct {
	runs, ephemeral, work, logs, artifacts, queue, suspend, slots DAGStatePath
	dagState, settings, scheduler, webhooks, claims               DAGStatePath
}

func stateRoots(from, to config.NamespacePaths) dagStateRoots {
	fromSpecs, toSpecs := namespaceCollectionSpecs(from), namespaceCollectionSpecs(to)
	collection := func(name string) DAGStatePath {
		return DAGStatePath{From: fromSpecs[name].dir, To: toSpecs[name].dir}
	}
	other := func(name string) DAGStatePath {
		return DAGStatePath{From: filepath.Join(from.OtherStateDir, name), To: filepath.Join(to.OtherStateDir, name)}
	}
	return dagStateRoots{
		runs:      DAGStatePath{From: from.DAGRunsDir, To: to.DAGRunsDir},
		ephemeral: other(ephemeralRunsDirName),
		work:      DAGStatePath{From: from.DAGRunWorkDir, To: to.DAGRunWorkDir},
		logs:      DAGStatePath{From: from.LogDir, To: to.LogDir},
		artifacts: DAGStatePath{From: from.ArtifactDir, To: to.ArtifactDir},
		queue:     collection(persis.CollectionQueue),
		suspend:   DAGStatePath{From: from.SuspendFlagsDir, To: to.SuspendFlagsDir},
		slots:     other(slotIndexDirName),
		dagState:  collection(persis.CollectionDAGState),
		settings:  collection(persis.CollectionDAGSettings),
		scheduler: collection(persis.CollectionSchedulerState),
		webhooks:  collection(persis.CollectionWebhooks),
		claims:    collection(persis.CollectionWebhookDAGClaims),
	}
}

// appendExisting adds rel in fromDir to paths, paired with rel in toDir,
// when it exists.
func appendExisting(paths *[]DAGStatePath, fromDir, toDir, rel string) error {
	found, err := pathExists(filepath.Join(fromDir, rel))
	if found {
		*paths = append(*paths, DAGStatePath{From: filepath.Join(fromDir, rel), To: filepath.Join(toDir, rel)})
	}
	return err
}

// appendWithin adds path to paths, paired with its place in toDir, when it
// exists, lies inside fromDir, and is not in seen, the paths added so far.
// A path outside, which a DAG set, stays.
func appendWithin(paths *[]DAGStatePath, seen map[string]struct{}, fromDir, toDir, path string) error {
	rel, err := filepath.Rel(fromDir, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil
	}
	if _, ok := seen[path]; ok {
		return nil
	}
	seen[path] = struct{}{}
	return appendExisting(paths, fromDir, toDir, rel)
}

// recordDirPath returns the directory, relative to its collection, that
// holds the records whose IDs begin with the segments.
func recordDirPath(segments ...string) string {
	for i, segment := range segments {
		segments[i] = escapeSegment(segment, true)
	}
	return filepath.Join(segments...)
}

// webhookIDOf returns the ID of the webhook that holds the claim of the DAG
// called name in the claims collection in dir, or "" when none does.
func webhookIDOf(ctx context.Context, dir, name string) (string, error) {
	rec, err := NewCollection(dir).Get(ctx, name)
	if errors.Is(err, persis.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var claim struct {
		WebhookID string `json:"webhookId"`
	}
	if err := persis.Decode(rec, &claim); err != nil {
		return "", fmt.Errorf("read the webhook claim of DAG %s: %w", name, err)
	}
	return claim.WebhookID, nil
}

// datedArtifactPaths returns the run directories and sidecars, kept by date
// in fromDir, of the runs of the DAG called name, paired with their places
// in toDir. A run directory that a DAG placed elsewhere stays there; its
// sidecar moves.
func datedArtifactPaths(fromDir, toDir, name string) ([]DAGStatePath, error) {
	segment := artifactpath.DAGNameSegment(name)
	days, err := fileutil.GlobIn(fromDir, "[0-9][0-9][0-9][0-9]/[0-9][0-9]/[0-9][0-9]")
	if err != nil {
		return nil, err
	}
	var paths []DAGStatePath
	for _, day := range days {
		entries, err := os.ReadDir(day)
		if err != nil {
			return nil, fmt.Errorf("read the artifacts of %s: %w", day, err)
		}
		rel, err := filepath.Rel(fromDir, day)
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if entry.IsDir() || !artifactpath.IsMetaName(entry.Name()) {
				continue
			}
			runDir := artifactpath.TrimMetaSuffix(entry.Name())
			parsed, ok := artifactpath.ParseRunDirName(runDir)
			if !ok || parsed.DAGName != segment {
				continue
			}
			record, err := fileartifact.ReadRecord(filepath.Join(day, entry.Name()))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, fmt.Errorf("read the artifact record %s: %w", filepath.Join(day, entry.Name()), err)
			}
			if record.Name != name {
				continue
			}
			for _, item := range []string{entry.Name(), runDir} {
				if err := appendExisting(&paths, fromDir, toDir, filepath.Join(rel, item)); err != nil {
					return nil, err
				}
			}
		}
	}
	return paths, nil
}

// recordFile returns the file that holds the record id, and false when no
// file does.
func (c *Collection) recordFile(id string) (string, bool, error) {
	path, err := c.filePath(id)
	if errors.Is(err, persis.ErrNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	path = c.existingPath(id, path)
	found, err := pathExists(path)
	return path, found, err
}

func pathExists(path string) (bool, error) {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, err
	}
}
