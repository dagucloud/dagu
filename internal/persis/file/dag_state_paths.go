// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/dagrun"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	fileartifact "github.com/dagucloud/dagu/v2/internal/persis/file/artifact"
	"github.com/dagucloud/dagu/v2/internal/persis/file/dag/dagindex"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/file/runpath"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
)

// DAGStatePath is a file or directory that holds state of one DAG in the
// stores of one project, and the path where the stores of another project
// keep it.
type DAGStatePath struct {
	From string
	To   string
}

// DAGStateKeys names the state that one DAG name keys.
type DAGStateKeys struct {
	// Name is the DAG's name, which keys its runs, logs, artifacts, DAG
	// state, and slot index, and which its runs' queue records name.
	Name string
	// Others names every other DAG, so a directory that a released version
	// named for one of them as well is left where it is.
	Others []string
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
// artifacts, the queue records of its runs, in whichever queue holds them,
// the DAG state it keeps for itself and for its sub-DAG runs, and slot
// index. Both are a project's paths while projects are on, and queued
// holds the queue records of from. A path that does not exist is left out.
// DAGFileStatePaths returns the state that a DAG's file name keys.
func DAGStatePaths(from, to config.ProjectPaths, keys DAGStateKeys, queued *QueueRecords) ([]DAGStatePath, error) {
	name := keys.Name
	roots := stateRoots(from, to)
	entries := []rootEntry{
		{&roots.runs, filedagrun.DAGDirName(roots.runs.From, name)},
		{&roots.ephemeral, filedagrun.DAGDirName(roots.ephemeral.From, name)},
		{&roots.work, filedagrun.DAGDirName(roots.work.From, name)},
		{&roots.logs, fileutil.SafeKey(name)},
		{&roots.artifacts, fileutil.SafeKey(name)},
		{&roots.slots, hex.EncodeToString([]byte(name))},
	}
	// Released versions named a DAG's directory of logs, and of artifacts
	// before artifacts were kept by date, with SafeName, which other names
	// can share.
	if legacy, own := fileutil.LegacySafeName(name, keys.Others); own && legacy != fileutil.SafeKey(name) {
		entries = append(entries, rootEntry{&roots.logs, legacy}, rootEntry{&roots.artifacts, legacy})
	}
	// The DAG state of the dag and root_dag scopes is kept by DAG name.
	for _, scope := range []dagrun.StateScope{dagrun.StateScopeDAG, dagrun.StateScopeRootDAG} {
		prefix := strings.TrimSuffix(store.DAGStateNamespaceIDPrefix(scope, name), "/")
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
	artifacts, err := datedArtifactPaths(from.ArtifactDir, to.ArtifactDir, name)
	if err != nil {
		return nil, err
	}
	paths = append(paths, artifacts...)
	records, err := queued.ofDAG(roots.runs.From, name)
	if err != nil {
		return nil, err
	}
	return append(paths, queued.moves(to, records)...), nil
}

// DAGFileStatePaths returns each file that holds state that the file name
// fileName, without its extension, keys in the stores on from, paired with
// where the stores on to keep it: the DAG's suspend flag, DAG settings,
// scheduler record, and webhook. A file that does not exist is left out.
func DAGFileStatePaths(ctx context.Context, from, to config.ProjectPaths, fileName string) ([]DAGStatePath, error) {
	var paths []DAGStatePath
	if err := appendExisting(&paths, from.SuspendFlagsDir, to.SuspendFlagsDir, dagindex.SuspendFlagName(fileName)); err != nil {
		return nil, err
	}
	fromSpecs, toSpecs := projectCollectionSpecs(from), projectCollectionSpecs(to)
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

// DAGRunPaths returns the run directories of the runs of the DAG called
// name in the stores on from, the default project's, that dest places in
// another project by the labels each run's latest attempt recorded, paired
// with their places in that project's stores. Each such run takes along its
// queue records that queued holds, in whichever queue, and, in from's own
// directories, the logs of every attempt and its artifacts. A directory
// that holds the logs of other runs as well, as in an older layout, stays;
// its run's files move one by one.
func DAGRunPaths(
	ctx context.Context, cfg *config.Config, from config.ProjectPaths, name string, queued *QueueRecords,
	dest func(labels []string) (config.ProjectPaths, bool),
) ([]DAGStatePath, error) {
	runsRoot := filepath.Join(from.DAGRunsDir, filedagrun.DAGDirName(from.DAGRunsDir, name))
	runDirs, err := filepath.Glob(filepath.Join(runsRoot, "dag-runs", "*", "*", "*", filedagrun.DAGRunDirPrefix+"*"))
	if err != nil {
		return nil, err
	}
	mapper := runpath.New(
		runpath.Dirs{Log: from.LogDir, Artifact: from.ArtifactDir},
		runpath.Dirs{Log: cfg.Paths.LogDir, Artifact: cfg.Paths.ArtifactDir},
		true,
	)
	var paths []DAGStatePath
	seen := make(map[string]struct{})
	for _, runDir := range runDirs {
		statuses, err := runStatuses(ctx, runDir)
		if err != nil {
			return nil, err
		}
		if len(statuses) == 0 {
			// A run without a readable attempt stays in from.
			continue
		}
		latest := statuses[0]
		to, ok := dest(latest.Labels)
		if !ok {
			continue
		}
		rel, err := filepath.Rel(from.DAGRunsDir, runDir)
		if err != nil {
			return nil, err
		}
		paths = append(paths, DAGStatePath{From: runDir, To: filepath.Join(to.DAGRunsDir, rel)})
		for _, status := range statuses {
			for _, log := range runLogs(status) {
				if err := appendRunLog(&paths, seen, from.LogDir, to.LogDir, mapper.ResolveLog(log)); err != nil {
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
		paths = append(paths, queued.moves(to, queued.byRun[ir.NewDAGRunRef(latest.Name, latest.DAGRunID)])...)
	}
	return paths, nil
}

// QueueRecords holds the records of every queue of one project's stores,
// its items and the admissions not yet published as items, by the run each
// names. A run's records lie in the queue it was enqueued to, which need not
// be named for its DAG, and a file name need not name its run: an admitted
// run's item is named by its admission.
type QueueRecords struct {
	dir string
	// byRun and byDAG hold the records' paths in dir, in the order of the
	// paths, by their run and by their run's DAG.
	byRun map[ir.DAGRunRef][]string
	byDAG map[string][]string
}

// ReadQueueRecords reads every record of the queues of the stores on p once.
// A file that names no run is left out.
func ReadQueueRecords(p config.ProjectPaths) (*QueueRecords, error) {
	queued := &QueueRecords{
		dir:   queueDirOf(p),
		byRun: make(map[ir.DAGRunRef][]string),
		byDAG: make(map[string][]string),
	}
	err := walkDir(queued.dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if path == queued.dir && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return err
		}
		if entry.IsDir() || filepath.Ext(path) != ".json" {
			return nil
		}
		data, err := fileutil.ReadFile(path)
		if err != nil {
			return err
		}
		var record struct {
			DAGRun ir.DAGRunRef `json:"dagRun"`
		}
		if json.Unmarshal(data, &record) != nil || record.DAGRun.Zero() {
			return nil
		}
		rel, err := filepath.Rel(queued.dir, path)
		if err != nil {
			return err
		}
		queued.byRun[record.DAGRun] = append(queued.byRun[record.DAGRun], rel)
		queued.byDAG[record.DAGRun.Name] = append(queued.byDAG[record.DAGRun.Name], rel)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return queued, nil
}

// ofDAG returns the records of the runs that the directory of the runs of the
// DAG called name in runsDir holds: those that name the DAG, and those that
// name another DAG whose directory the file system resolves to the same one,
// as one that ignores case does for a name that differs only in case.
func (q *QueueRecords) ofDAG(runsDir, name string) ([]string, error) {
	dirOf := func(name string) (os.FileInfo, error) {
		info, err := os.Stat(filepath.Join(runsDir, filedagrun.DAGDirName(runsDir, name)))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return info, err
	}
	dir, err := dirOf(name)
	if err != nil {
		return nil, err
	}
	var rels []string
	for _, other := range slices.Sorted(maps.Keys(q.byDAG)) {
		same := other == name
		if !same && dir != nil {
			otherDir, err := dirOf(other)
			if err != nil {
				return nil, err
			}
			same = otherDir != nil && os.SameFile(dir, otherDir)
		}
		if same {
			rels = append(rels, q.byDAG[other]...)
		}
	}
	return rels, nil
}

// moves pairs each of the records at rels with its place in the stores on to.
func (q *QueueRecords) moves(to config.ProjectPaths, rels []string) []DAGStatePath {
	paths := make([]DAGStatePath, 0, len(rels))
	for _, rel := range rels {
		paths = append(paths, DAGStatePath{From: filepath.Join(q.dir, rel), To: filepath.Join(queueDirOf(to), rel)})
	}
	return paths
}

// queueDirOf returns the directory of the queues of the stores on p.
func queueDirOf(p config.ProjectPaths) string {
	return projectCollectionSpecs(p)[persis.CollectionQueue].dir
}

// runStatuses returns the status of each attempt of the run in runDir that
// can be read, the latest first.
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
		if status, err := attempt.ReadStatus(ctx); err == nil {
			statuses = append(statuses, status)
		}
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

// appendRunLog adds the directory of one run's logs that holds the log at
// path, <DAG>/<run>/ in fromDir, paired with its place in toDir. A log kept
// directly in a DAG's directory, which other runs share, moves on its own.
func appendRunLog(paths *[]DAGStatePath, seen map[string]struct{}, fromDir, toDir, path string) error {
	rel, err := filepath.Rel(fromDir, path)
	if err != nil {
		return nil
	}
	parts := strings.Split(rel, string(filepath.Separator))
	if len(parts) > 2 {
		path = filepath.Join(fromDir, parts[0], parts[1])
	}
	return appendWithin(paths, seen, fromDir, toDir, path)
}

// DAGStateRoots returns the directories of the stores on from that DAG
// state lies in, paired with those of the stores on to.
func DAGStateRoots(from, to config.ProjectPaths) []DAGStatePath {
	roots := stateRoots(from, to)
	return []DAGStatePath{
		roots.runs, roots.ephemeral, roots.work, roots.logs, roots.artifacts, roots.queue,
		roots.suspend, roots.slots, roots.dagState, roots.settings, roots.scheduler,
		roots.webhooks, roots.claims,
	}
}

// dagStateRoots holds the directories of the stores that DAG state lies
// in, each with its place in the stores of another project.
type dagStateRoots struct {
	runs, ephemeral, work, logs, artifacts, queue, suspend, slots DAGStatePath
	dagState, settings, scheduler, webhooks, claims               DAGStatePath
}

func stateRoots(from, to config.ProjectPaths) dagStateRoots {
	fromSpecs, toSpecs := projectCollectionSpecs(from), projectCollectionSpecs(to)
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
	days, err := filepath.Glob(filepath.Join(fromDir, "[0-9][0-9][0-9][0-9]", "[0-9][0-9]", "[0-9][0-9]"))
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
