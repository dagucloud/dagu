// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger"
	"github.com/dagucloud/dagu/v2/internal/cmn/logger/tag"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/dag/dagindex"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/project"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// setApartDirName holds the state of each project beside the others in a
// path set apart, and beside a link's target.
const setApartDirName = ".projects"

// attentionItem is one item that needs attention.
type attentionItem struct {
	Kind string `json:"kind"`
	// DAG is the DAG name the item is about.
	DAG string `json:"dag"`
	// Projects names the projects the item involves.
	Projects []string `json:"projects"`
}

// planWorkspaceMoves plans the moves of the state of each workspace DAG
// from the default project into the project of its workspace, names giving
// each workspace's project.
//
// v2 keeps most of a DAG's state by the DAG's name, so DAGs of the same name
// share it. A name that only one project's DAGs have moves with all of that
// state. For a name that DAGs of several projects have, each run moves to
// the project of the workspace that the run's labels name, as v2 showed it
// to that workspace's users, and the rest stays in the default project.
// The runs of a name that a file of an unsure placement has, one that does
// not build or does not load until its label is settled, move by their
// labels the same way, and the rest goes as the name's DAGs decide.
// Names whose runs share a directory, as cleanup and cleanup.yaml, split
// that directory's runs the same way, and each name's other state goes as
// that name alone decides.
//
// Each workspace's project gets a copy of v2's last scheduler tick, and the
// project of a name that only its DAGs have a copy of the name's scheduler
// watermark and saved catch-up slots, which v2 keeps for every DAG
// together; see copySchedulerState.
//
// v2 keeps the suspend flag, DAG settings, scheduler record, and webhook of
// a DAG by its file's name, which follows its file's project; see
// fileStateOwners. A suspend flag that files of several projects share is
// copied to each of them, so no suspended DAG resumes.
//
// Each name or file name that several projects share is recorded for the
// migration report.
func planWorkspaceMoves(
	ctx context.Context, cfg *config.Config, names map[string]string, dags []scannedDAG,
	sameFileSystem func(a, b string) (bool, error),
) ([]move, error) {
	from, err := cfg.ProjectPaths(project.DefaultName)
	if err != nil {
		return nil, err
	}
	paths := make(map[string]config.ProjectPaths, len(names))
	for ws, name := range names {
		to, err := cfg.ProjectPaths(name)
		if err != nil {
			return nil, err
		}
		if err := linkStateRoots(ctx, from, to, name, sameFileSystem); err != nil {
			return nil, err
		}
		paths[ws] = to
	}
	allNames := make([]string, 0, len(dags))
	for _, dag := range dags {
		allNames = append(allNames, dag.name)
	}
	byRunLabels := func(labels []string) (config.ProjectPaths, bool) {
		ws, ok := workspace.WorkspaceNameFromLabels(ir.NewLabels(labels))
		to, found := paths[ws]
		return to, ok && found
	}

	var moves []move
	runDir := func(name string) string { return filedagrun.DAGDirName(from.DAGRunsDir, name) }
	dirOwners := groupOwners(dags, func(dag scannedDAG) string { return runDir(dag.name) })
	nameOwners := groupOwners(dags, func(dag scannedDAG) string { return dag.name })
	// unsure holds, by planKey of a run directory, the directories that a
	// file of an unsure placement keys: no such file claims their runs.
	unsure := make(map[string]bool)
	for _, dag := range dags {
		if dag.unsure() {
			unsure[planKey(runDir(dag.name))] = true
		}
	}
	planned := make(map[string]bool)
	split := make(map[string]bool)
	// watermarks holds, by workspace, the DAG names whose scheduler
	// watermarks its project gets.
	watermarks := make(map[string][]string)
	for _, dag := range dags {
		dirKey := planKey(runDir(dag.name))
		shared := len(dirOwners[dirKey]) > 1
		sharedRuns := shared || unsure[dirKey]
		if (dag.workspace == "" && !sharedRuns) || !keysOwnState(from, dag.name) || planned[planKey(dag.name)] {
			continue
		}
		planned[planKey(dag.name)] = true
		var found []persisfile.DAGStatePath
		if sharedRuns && !split[dirKey] {
			split[dirKey] = true
			for _, spelling := range spellings(dags, dirKey, runDir) {
				runs, err := persisfile.DAGRunPaths(ctx, cfg, from, spelling, byRunLabels)
				if err != nil {
					return nil, err
				}
				found = append(found, runs...)
			}
		}
		if dag.workspace != "" && len(nameOwners[planKey(dag.name)]) == 1 {
			state, err := persisfile.DAGStatePaths(from, paths[dag.workspace], persisfile.DAGStateKeys{
				Name:       dag.name,
				OwnQueue:   ownsQueue(cfg, dags, dag),
				Others:     slices.DeleteFunc(slices.Clone(allNames), func(n string) bool { return n == dag.name }),
				SharedRuns: sharedRuns,
			})
			if err != nil {
				return nil, err
			}
			found = append(found, state...)
			watermarks[dag.workspace] = append(watermarks[dag.workspace], dag.name)
		}
		moves = appendMoves(moves, found)
	}
	if err := copySchedulerState(ctx, from, paths, watermarks); err != nil {
		return nil, fmt.Errorf("plan the migration: %w", err)
	}

	fileOwner := fileStateOwners(dags)
	flagOwners := groupOwners(dags, func(dag scannedDAG) string { return dagindex.SuspendFlagName(dag.fileName) })
	planned = make(map[string]bool)
	for _, dag := range dags {
		key := planKey(dag.fileName)
		if dag.fileName == "" || planned[key] {
			continue
		}
		planned[key] = true
		flag := dagindex.SuspendFlagName(dag.fileName)
		flagShared := len(flagOwners[planKey(flag)]) > 1
		if flagShared {
			for _, ws := range flagOwners[planKey(flag)] {
				if ws != "" {
					if err := copySuspendFlag(from, paths[ws], flag); err != nil {
						return nil, err
					}
				}
			}
		}
		ws := fileOwner[key]
		if ws == "" {
			continue
		}
		found, err := persisfile.DAGFileStatePaths(ctx, from, paths[ws], dag.fileName)
		if err != nil {
			return nil, err
		}
		if flagShared {
			found = slices.DeleteFunc(found, func(p persisfile.DAGStatePath) bool {
				return p.From == filepath.Join(from.SuspendFlagsDir, flag)
			})
		}
		moves = appendMoves(moves, found)
	}

	return uniqueMoves(moves), nil
}

// sharedNameItems returns the attention item of each DAG name, among dags,
// whose runs DAGs of more than one project keep in one directory of the
// stores on from, and of each DAG file name that files of more than one
// project share. names gives the name of each workspace's project.
func sharedNameItems(dags []scannedDAG, names map[string]string, from config.ProjectPaths) []attentionItem {
	projectOf := func(ws string) string {
		if ws == "" {
			return project.DefaultName
		}
		return names[ws]
	}
	runDir := func(name string) string { return filedagrun.DAGDirName(from.DAGRunsDir, name) }
	dirOwners := groupOwners(dags, func(dag scannedDAG) string { return runDir(dag.name) })
	fileOwners := groupOwners(dags, func(dag scannedDAG) string { return dag.fileName })
	var items []attentionItem
	seen := make(map[string]bool)
	for _, dag := range dags {
		key := planKey(runDir(dag.name))
		if owners := dirOwners[key]; len(owners) > 1 && !seen[key] && keysOwnState(from, dag.name) {
			seen[key] = true
			items = append(items, sharedItem(attentionSharedName, dag.name, owners, projectOf))
		}
	}
	seen = make(map[string]bool)
	for _, dag := range dags {
		key := planKey(dag.fileName)
		if owners := fileOwners[key]; dag.fileName != "" && len(owners) > 1 && !seen[key] {
			seen[key] = true
			items = append(items, sharedItem(attentionSharedFileName, dag.fileName, owners, projectOf))
		}
	}
	return items
}

// fileStateOwners returns, by planKey of a file name, the workspace whose
// project gets the state v2 keeps by that file name, "" for the default
// project. Files of one name in several projects, which only recursive
// discovery finds, leave it in the default project when it has such a file,
// else give it to the project of the one whose path sorts first, as dags
// are sorted, so v2's webhook URL of the name keeps reaching a DAG with its
// webhook.
func fileStateOwners(dags []scannedDAG) map[string]string {
	owners := make(map[string]string)
	for _, dag := range dags {
		key := planKey(dag.fileName)
		owner, seen := owners[key]
		switch {
		case !seen:
			owners[key] = dag.workspace
		case owner != "" && dag.workspace == "":
			owners[key] = ""
		}
	}
	return owners
}

// groupOwners returns, by planKey of the key of each DAG of dags, the
// workspaces of the DAGs with that key, "" for the default project, in the
// order of dags.
func groupOwners(dags []scannedDAG, key func(scannedDAG) string) map[string][]string {
	owners := make(map[string][]string)
	for _, dag := range dags {
		k := planKey(key(dag))
		if !slices.Contains(owners[k], dag.workspace) {
			owners[k] = append(owners[k], dag.workspace)
		}
	}
	return owners
}

// sharedItem returns the attention item of kind for the name that the
// workspaces owners share.
func sharedItem(kind, name string, owners []string, projectOf func(string) string) attentionItem {
	projects := make([]string, 0, len(owners))
	for _, ws := range owners {
		projects = append(projects, projectOf(ws))
	}
	slices.Sort(projects)
	return attentionItem{Kind: kind, DAG: name, Projects: projects}
}

// copySuspendFlag copies the suspend flag of the default project's stores
// on from to the stores on to, unless to holds it already.
func copySuspendFlag(from, to config.ProjectPaths, flag string) error {
	data, err := fileutil.ReadFile(filepath.Join(from.SuspendFlagsDir, flag))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("plan the migration: %w", err)
	}
	target := filepath.Join(to.SuspendFlagsDir, flag)
	if found, err := exists(target); err != nil || found {
		return err
	}
	if err := fileutil.MkdirAll(to.SuspendFlagsDir, dirPerm); err != nil {
		return err
	}
	return fileutil.WriteFileAtomic(target, data, filePerm)
}

// copySchedulerState gives the project of each workspace in to from's last
// tick, and the scheduler watermarks and saved catch-up slots that the stores
// on from keep for the DAG names names gives it, so its schedules go on from
// where v2 left them instead of replaying their catch-up windows. v2 keeps
// them for every DAG in shared records, so they are copied; the default
// project drops its copies once it has no DAG of the name. What the project
// has already, as from an earlier attempt, is kept.
func copySchedulerState(ctx context.Context, from config.ProjectPaths, to map[string]config.ProjectPaths, names map[string][]string) error {
	src := schedulerStateStore(from)
	state, err := src.Load(ctx)
	if err != nil {
		return err
	}
	slots, err := src.LoadCatchup(ctx)
	if err != nil {
		return err
	}
	for _, ws := range slices.Sorted(maps.Keys(to)) {
		got, err := schedulerStateStore(to[ws]).Load(ctx)
		if err != nil {
			return err
		}
		// A store that has read no record writes the state record too, since
		// the scheduler reads the last tick only beside one.
		dst := schedulerStateStore(to[ws])
		gotSlots, err := dst.LoadCatchup(ctx)
		if err != nil {
			return err
		}
		if gotSlots == nil {
			gotSlots = make(map[string][]time.Time)
		}
		if got.LastTick.IsZero() {
			got.LastTick = state.LastTick
		}
		for _, name := range names[ws] {
			if wm, ok := state.DAGs[name]; ok {
				if _, has := got.DAGs[name]; !has {
					got.DAGs[name] = wm
				}
			}
			if saved, ok := slots[name]; ok {
				if _, has := gotSlots[name]; !has {
					gotSlots[name] = saved
				}
			}
		}
		if err := dst.Save(ctx, got); err != nil {
			return err
		}
		if len(gotSlots) > 0 {
			if err := dst.SaveCatchup(ctx, gotSlots); err != nil {
				return err
			}
		}
	}
	return nil
}

// schedulerStateStore returns the scheduler state of the stores on p.
func schedulerStateStore(p config.ProjectPaths) *store.SchedulerStateStore {
	return store.NewSchedulerStateStore(persisfile.NewProjectBackend(p).Collection(persis.CollectionSchedulerState))
}

func appendMoves(moves []move, paths []persisfile.DAGStatePath) []move {
	for _, path := range paths {
		moves = append(moves, move{From: path.From, To: path.To})
	}
	return moves
}

// spellings returns each DAG name, among dags, whose run directory, as
// runDir gives it, has the planKey key. File systems that ignore case keep
// the runs of names that differ only in case in one place.
func spellings(dags []scannedDAG, key string, runDir func(string) string) []string {
	var names []string
	for _, dag := range dags {
		if planKey(runDir(dag.name)) == key && !slices.Contains(names, dag.name) {
			names = append(names, dag.name)
		}
	}
	return names
}

// ownsQueue reports whether dag's runs wait in the queue of its own name,
// which no queue of config.yaml and no other DAG uses.
func ownsQueue(cfg *config.Config, dags []scannedDAG, dag scannedDAG) bool {
	if dag.queue != "" && dag.queue != dag.name {
		return false
	}
	if slices.ContainsFunc(cfg.Queues.Config, func(q config.QueueConfig) bool { return q.Name == dag.name }) {
		return false
	}
	return !slices.ContainsFunc(dags, func(other scannedDAG) bool {
		return other.name != dag.name && other.queue == dag.name
	})
}

// keysOwnState reports whether the DAG name keys state of its own in the
// stores on from. An empty name, or one whose run directory is the root of
// every DAG's runs, as .yaml, keys none.
func keysOwnState(from config.ProjectPaths, name string) bool {
	if name == "" {
		return false
	}
	dir := filepath.Clean(filedagrun.DAGDirName(from.DAGRunsDir, name))
	return dir != "." && dir != ".."
}

// uniqueMoves drops each move of a path that an earlier move moves, as when
// two spellings of a name name one directory.
func uniqueMoves(moves []move) []move {
	seen := make(map[string]bool, len(moves))
	return slices.DeleteFunc(moves, func(mv move) bool {
		key := planKey(mv.From)
		if seen[key] {
			return true
		}
		seen[key] = true
		return false
	})
}

// linkStateRoots keeps on the disk a link leads to the state that moves
// from a store directory of from that is a symbolic link or a junction to
// another file system, as version 2 kept the default project's: the
// directory of to becomes a link to a directory beside the default
// project's in the link's target, so the state moves by rename. Where the
// link cannot be made, as on Windows without the privilege to create
// symbolic links, the directory stays plain and the state is copied. A
// link that an attempt killed partway left is completed, or made again when
// it leads nowhere; any other directory of to that exists is left as it is.
func linkStateRoots(
	ctx context.Context, from, to config.ProjectPaths, name string, sameFileSystem func(a, b string) (bool, error),
) error {
	for _, root := range persisfile.DAGStateRoots(from, to) {
		info, err := os.Lstat(root.From)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("plan the migration: %w", err)
		}
		_, link, err := readLink(root.From, info.Mode())
		if err != nil {
			return fmt.Errorf("plan the migration: %w", err)
		}
		if !link {
			continue
		}
		real, err := realPath(root.From)
		if err != nil {
			return fmt.Errorf("plan the migration: %w", err)
		}
		target := filepath.Join(real, setApartDirName, name)
		if filepath.Base(real) == project.DefaultName && filepath.Base(filepath.Dir(real)) == setApartDirName {
			target = filepath.Join(filepath.Dir(real), name)
		}
		missing, err := needsLink(root.To, target)
		if err != nil {
			return fmt.Errorf("plan the migration: %w", err)
		}
		if !missing {
			continue
		}
		same, err := sameFileSystem(real, root.To)
		if err != nil {
			return fmt.Errorf("plan the migration: %w", err)
		}
		if same {
			continue
		}
		// The target goes first, so a link never leads nowhere.
		for _, dir := range []string{target, filepath.Dir(root.To)} {
			if err := fileutil.MkdirAll(dir, dirPerm); err != nil {
				return err
			}
		}
		if err := os.Symlink(target, root.To); err != nil {
			logger.Warn(ctx, "Copying a project's state off the disk a link leads to, since the link cannot be made; "+
				"on Windows, creating symbolic links needs Developer Mode or an elevated process",
				tag.Name(name), tag.Path(root.To), tag.Error(err))
		}
	}
	return nil
}

// needsLink reports whether path, the directory of a project's store, is to
// be made a link to target. A link to target that an earlier attempt made
// gets target back when it is gone, and a link that leads nowhere is
// removed to be made again.
func needsLink(path, target string) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	dest, link, err := readLink(path, info.Mode())
	if err != nil || !link {
		return false, err
	}
	if filepath.Clean(dest) == filepath.Clean(target) {
		return false, fileutil.MkdirAll(target, dirPerm)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	return true, fileutil.Remove(path)
}
