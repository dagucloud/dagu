// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/dagucloud/dagu/v2/internal/cmn/artifactpath"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v2/internal/persis/file/runpath"
)

// subRunMovePlanner returns the planner of the moves that put the logs and
// artifacts of each v2 sub-DAG run beside its record. A sub-DAG run's
// record lies in its root run's directory, which moved to the root DAG's
// namespace, while its logs and artifacts moved by the sub-DAG's name. When
// the two DAGs are in different namespaces, the record's namespace reads the
// sub-DAG run's logs and artifacts under its own directories, where they are
// not. Each such directory moves there, found by the path the record names.
func subRunMovePlanner(cfg *config.Config) func(context.Context) ([]move, error) {
	return func(ctx context.Context) ([]move, error) {
		holders, err := v2RunHolders(ctx, cfg)
		if err != nil || len(holders) < 2 {
			return nil, err
		}
		legacy := runpath.Dirs{Log: cfg.Paths.LogDir, Artifact: cfg.Paths.ArtifactDir}
		seen := make(map[string]struct{})
		var moves []move
		for i, holder := range holders {
			others := slices.Concat(holders[:i], holders[i+1:])
			subRuns, err := subRunDirs(holder.DAGRunsDir)
			if err != nil {
				return nil, err
			}
			mapper := runpath.New(runpath.Dirs{Log: holder.LogDir, Artifact: holder.ArtifactDir}, legacy, true)
			for _, dir := range subRuns {
				statuses, err := attemptStatuses(ctx, dir)
				if err != nil {
					return nil, err
				}
				for _, status := range statuses {
					for _, log := range statusLogs(status) {
						if moves, _, err = appendStray(moves, seen, holder.LogDir,
							logUnit(holder.LogDir, mapper.ResolveLog(log), status), logDirs(others)); err != nil {
							return nil, err
						}
					}
					if status.ArchiveDir != "" {
						moves, err = appendStrayArtifact(moves, seen, holder, mapper.ResolveArtifact(status.ArchiveDir), status, others)
						if err != nil {
							return nil, err
						}
					}
				}
			}
		}
		return moves, nil
	}
}

// v2RunHolders returns the paths of the namespaces that hold runs from v2:
// the default namespace and each migrated one. It returns only the default
// namespace's when no namespace was migrated.
func v2RunHolders(ctx context.Context, cfg *config.Config) ([]config.NamespacePaths, error) {
	namespaces, err := namespaceregistry.New(cfg.Paths.DataDir).List(ctx)
	if err != nil {
		return nil, err
	}
	names := []string{namespace.DefaultName}
	for _, p := range namespaces {
		if p.MigratedFrom != "" {
			names = append(names, p.Name)
		}
	}
	holders := make([]config.NamespacePaths, 0, len(names))
	for _, name := range names {
		paths, err := cfg.NamespacePaths(name)
		if err != nil {
			return nil, err
		}
		holders = append(holders, paths)
	}
	return holders, nil
}

// subRunDirs returns the directory of each sub-DAG run recorded in the run
// directories under runsDir. A directory that cannot be read fails the
// plan, so the next start plans again.
func subRunDirs(runsDir string) ([]string, error) {
	runs := []string{"*", "dag-runs", "*", "*", "*", filedagrun.DAGRunDirPrefix + "*"}
	var dirs []string
	for _, tail := range [][]string{
		{filedagrun.SubDAGRunsDir, "*"},
		{filedagrun.LegacySubDAGRunsDir, filedagrun.LegacySubDAGRunDirPrefix + "*"},
	} {
		found, err := matchDirs(runsDir, slices.Concat(runs, tail))
		if err != nil {
			return nil, fmt.Errorf("find sub-DAG runs: %w", err)
		}
		dirs = append(dirs, found...)
	}
	return dirs, nil
}

// matchDirs returns the directories under dir whose path below it matches
// patterns, one per level. Unlike filepath.Glob, it reports a directory it
// cannot read; one that does not exist matches nothing.
func matchDirs(dir string, patterns []string) ([]string, error) {
	if len(patterns) == 0 {
		return []string{dir}, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var dirs []string
	for _, entry := range entries {
		ok, err := filepath.Match(patterns[0], entry.Name())
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		// A link to a directory, as migration leaves for state kept on
		// another disk, counts as the directory.
		if !entry.IsDir() {
			if entry.Type()&fs.ModeSymlink == 0 {
				continue
			}
			info, err := os.Stat(path)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if !info.IsDir() {
				continue
			}
		}
		found, err := matchDirs(path, patterns[1:])
		if err != nil {
			return nil, err
		}
		dirs = append(dirs, found...)
	}
	return dirs, nil
}

// attemptStatuses returns the status of each attempt of the run in dir that
// can be read. A record that is missing or cannot be decoded is skipped; a
// failed read fails the plan, so the next start plans again.
func attemptStatuses(ctx context.Context, dir string) ([]*ir.DAGRunStatus, error) {
	run, err := filedagrun.NewDAGRun(dir)
	if err != nil {
		return nil, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var statuses []*ir.DAGRunStatus
	for _, entry := range entries {
		if !entry.IsDir() || !filedagrun.IsAttemptDirName(entry.Name()) {
			continue
		}
		attempt, err := run.AttemptByDir(entry.Name(), nil)
		if err != nil {
			continue
		}
		status, err := attempt.ReadStatus(ctx)
		switch {
		case err == nil:
			statuses = append(statuses, status)
		case errors.Is(err, filedagrun.ErrReadFailed) && !errors.Is(err, fs.ErrNotExist):
			return nil, fmt.Errorf("read the status of %s: %w", filepath.Join(dir, entry.Name()), err)
		}
	}
	return statuses, nil
}

// statusLogs returns the log and step output paths that status records.
func statusLogs(status *ir.DAGRunStatus) []string {
	logs := []string{status.Log}
	for _, node := range status.NodesInRunOrder() {
		if node != nil {
			logs = append(logs, node.Stdout, node.Stderr)
		}
	}
	return slices.DeleteFunc(logs, func(log string) bool { return log == "" })
}

// logUnit returns, relative to logDir, the directory of the logs of the run
// of status that holds the log at path, .../<DAG>/<run>, or the log itself
// when it lies directly in the DAG's directory. The DAG's directory may lie
// in a log directory the DAG set inside logDir. It returns "" when no
// directory of the path is the DAG's with the run's directory or file in it,
// so a directory that holds other runs' logs stays.
func logUnit(logDir, path string, status *ir.DAGRunStatus) string {
	rel, ok := within(logDir, path)
	if !ok {
		return ""
	}
	parts := strings.Split(rel, string(filepath.Separator))
	// A sub-DAG run in its parent's process may keep its log directly in
	// logDir, named for the run.
	if len(parts) == 1 && strings.Contains(parts[0], status.DAGRunID) {
		return rel
	}
	// The outermost match wins, so a runner directory inside the run's
	// directory moves with it.
	for i := 0; i < len(parts)-1; i++ {
		if isDAGDir(parts[i], status.Name) && strings.Contains(parts[i+1], status.DAGRunID) {
			return filepath.Join(parts[:i+2]...)
		}
		// A runner keeps its steps' logs in run_<time>_<attempt ID> of
		// the log directory it was given, which for a sub-DAG run in the
		// parent's process may be the log directory itself.
		if status.AttemptID != "" && strings.HasPrefix(parts[i], runnerLogDirPrefix) &&
			strings.HasSuffix(parts[i], "_"+status.AttemptID) {
			return filepath.Join(parts[:i+1]...)
		}
	}
	return ""
}

// runnerLogDirPrefix starts the directory where a runner keeps the logs of
// its steps.
const runnerLogDirPrefix = "run_"

// isDAGDir reports whether dir is a name under which a released version
// kept the logs or artifacts of the DAG called name.
func isDAGDir(dir, name string) bool {
	legacy, _ := fileutil.LegacySafeName(name, nil)
	return dir == fileutil.SafeKey(name) || dir == legacy
}

// artifactUnit returns, relative to artifactDir, the artifact directory of
// the run of status at path: .../YYYY/MM/DD/<run> as artifacts are kept by
// date, or .../<DAG>/<run> as before, also inside an artifact directory the
// DAG set. It returns "" for any other path, which stays.
func artifactUnit(artifactDir, path string, status *ir.DAGRunStatus) string {
	rel, ok := within(artifactDir, path)
	if !ok {
		return ""
	}
	parts := strings.Split(rel, string(filepath.Separator))
	n := len(parts)
	switch {
	case n >= 4 && legacyArtifactYear.MatchString(parts[n-4]) &&
		strings.HasSuffix(parts[n-1], artifactpath.RunSuffix(status.DAGRunID)):
		return rel
	case n >= 2 && isDAGDir(parts[n-2], status.Name) && strings.Contains(parts[n-1], status.DAGRunID):
		return rel
	}
	return ""
}

// legacyArtifactYear matches the year directory of the artifacts kept by
// date.
var legacyArtifactYear = regexp.MustCompile(`^[0-9]{4}$`)

// appendStrayArtifact adds the moves of the artifact directory of the run of
// status at path, and of its sidecar, when they lie in another namespace's
// artifact directory instead of holder's.
func appendStrayArtifact(
	moves []move, seen map[string]struct{}, holder config.NamespacePaths, path string,
	status *ir.DAGRunStatus, others []config.NamespacePaths,
) ([]move, error) {
	rel := artifactUnit(holder.ArtifactDir, path, status)
	if rel == "" {
		return moves, nil
	}
	moves, src, err := appendStray(moves, seen, holder.ArtifactDir, rel, artifactDirs(others))
	if err != nil || src == "" {
		return moves, err
	}
	if meta, ok := artifactpath.MetaPath(src, filepath.Join(src, rel)); ok {
		if metaRel, ok := within(src, meta); ok {
			moves, _, err = appendStray(moves, seen, holder.ArtifactDir, metaRel, []string{src})
		}
	}
	return moves, err
}

// appendStray adds the move of rel into holderDir from the first of dirs
// that holds it, when holderDir lacks it, and returns that directory. A rel
// that is empty, seen already, or found nowhere adds nothing. A failed check
// fails the plan, so the next start plans again.
func appendStray(moves []move, seen map[string]struct{}, holderDir, rel string, dirs []string) ([]move, string, error) {
	if rel == "" {
		return moves, "", nil
	}
	to := filepath.Join(holderDir, rel)
	if _, ok := seen[planKey(to)]; ok {
		return moves, "", nil
	}
	seen[planKey(to)] = struct{}{}
	if found, err := exists(to); err != nil || found {
		return moves, "", err
	}
	for _, dir := range dirs {
		if planKey(dir) == planKey(holderDir) {
			continue
		}
		from := filepath.Join(dir, rel)
		// Records of two namespaces may name one path, as when two root runs
		// share a run ID; the path moves once, for the first record.
		if _, ok := seen[planKey(from)]; ok {
			return moves, "", nil
		}
		found, err := exists(from)
		if err != nil {
			return moves, "", err
		}
		if found {
			seen[planKey(from)] = struct{}{}
			return append(moves, move{From: from, To: to}), dir, nil
		}
	}
	return moves, "", nil
}

func logDirs(paths []config.NamespacePaths) []string {
	dirs := make([]string, len(paths))
	for i, p := range paths {
		dirs[i] = p.LogDir
	}
	return dirs
}

func artifactDirs(paths []config.NamespacePaths) []string {
	dirs := make([]string, len(paths))
	for i, p := range paths {
		dirs[i] = p.ArtifactDir
	}
	return dirs
}

// within returns path relative to dir when it lies inside dir.
func within(dir, path string) (string, bool) {
	rel, err := filepath.Rel(dir, path)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) ||
		filepath.IsAbs(rel) {
		return "", false
	}
	return rel, true
}
