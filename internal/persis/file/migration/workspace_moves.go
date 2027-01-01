// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"context"
	"encoding/json"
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
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis"
	persisfile "github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/dag/dagindex"
	filedagrun "github.com/dagucloud/dagu/v2/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v2/internal/persis/store"
	"github.com/dagucloud/dagu/v2/internal/workspace"
)

// setApartDirName holds the state of each namespace beside the others in a
// path set apart, and beside a link's target.
const setApartDirName = ".namespaces"

// attentionItem is one item that needs attention.
type attentionItem struct {
	Kind string `json:"kind"`
	// DAG is the DAG name the item is about.
	DAG string `json:"dag"`
	// Namespaces names the namespaces the item involves.
	Namespaces []string `json:"namespaces"`
}

// UnmarshalJSON also reads the key projects that older versions wrote.
// When both keys are present, namespaces wins.
func (a *attentionItem) UnmarshalJSON(data []byte) error {
	type plain attentionItem
	var decoded struct {
		plain
		LegacyNamespaces []string `json:"projects"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*a = attentionItem(decoded.plain)
	if a.Namespaces == nil {
		a.Namespaces = decoded.LegacyNamespaces
	}
	return nil
}

// planWorkspaceMoves plans the moves of the state of each workspace DAG
// from the default namespace into the namespace of its workspace, names giving
// each workspace's namespace.
//
// v2 keeps most of a DAG's state by the DAG's name, so DAGs of the same name
// share it, and shows each run to the users of the workspace that the run's
// own labels name. A run whose labels name a workspace moves to that
// workspace's namespace, whatever the DAG files say now. Any other run goes
// with the DAGs whose name keys its directory when they are of one namespace
// and none is of an unsure placement, one that does not build or does not
// load until its label is settled; else it stays in the default namespace.
// Names whose runs share a directory, as cleanup and cleanup.yaml, place
// that directory's runs together. A name that only one namespace's DAGs have
// moves the rest of its state there, and its run directory as a whole when
// all of its runs go there too. A directory that moves so but holds what
// moves elsewhere, as the logs of another DAG's run, moves entry by entry.
//
// Each workspace's namespace gets a copy of v2's last scheduler tick, and the
// namespace of a name that only its DAGs have a copy of the name's scheduler
// watermark and saved catch-up slots, which v2 keeps for every DAG
// together; see copySchedulerState.
//
// v2 keeps the suspend flag, DAG settings, scheduler record, and webhook of
// a DAG by its file's name, which follows its file's namespace; see
// fileStateOwners. A suspend flag that files of several namespaces share is
// copied to each of them, so no suspended DAG resumes.
//
// Each name or file name that several namespaces share is recorded for the
// migration report.
func planWorkspaceMoves(
	ctx context.Context, cfg *config.Config, names map[string]string, dags []scannedDAG,
	sameFileSystem func(a, b string) (bool, error),
) ([]move, error) {
	from, err := cfg.NamespacePaths(namespace.DefaultName)
	if err != nil {
		return nil, err
	}
	paths := make(map[string]config.NamespacePaths, len(names))
	for ws, name := range names {
		to, err := cfg.NamespacePaths(name)
		if err != nil {
			return nil, err
		}
		if err := linkStateRoots(ctx, from, to, name, sameFileSystem); err != nil {
			return nil, err
		}
		paths[ws] = to
	}
	owners := runOwners(dags, from.DAGRunsDir)
	placement, err := placeRuns(ctx, from.DAGRunsDir, paths, owners)
	if err != nil {
		return nil, err
	}
	allNames := make([]string, 0, len(dags))
	for _, dag := range dags {
		allNames = append(allNames, dag.name)
	}
	found, err := persisfile.DAGRunPaths(ctx, cfg, from, placement.moves)
	if err != nil {
		return nil, err
	}
	moves := appendMoves(nil, found)

	runDir := func(name string) string { return filedagrun.DAGDirName(from.DAGRunsDir, name) }
	nameOwners := groupOwners(dags, func(dag scannedDAG) string { return dag.name })
	planned := make(map[string]bool)
	// watermarks holds, by workspace, the DAG names whose scheduler
	// watermarks its namespace gets.
	watermarks := make(map[string][]string)
	for _, dag := range dags {
		if dag.workspace == "" || !keysOwnState(from, dag.name) || planned[planKey(dag.name)] ||
			len(nameOwners[planKey(dag.name)]) > 1 {
			continue
		}
		planned[planKey(dag.name)] = true
		dirKey := planKey(runDir(dag.name))
		state, err := persisfile.DAGStatePaths(from, paths[dag.workspace], persisfile.DAGStateKeys{
			Name:       dag.name,
			OwnQueue:   ownsQueue(cfg, dags, dag),
			Others:     slices.DeleteFunc(slices.Clone(allNames), func(n string) bool { return n == dag.name }),
			SharedRuns: owners[dirKey] == "" || placement.split[dirKey],
		})
		if err != nil {
			return nil, err
		}
		moves = appendMoves(moves, state)
		watermarks[dag.workspace] = append(watermarks[dag.workspace], dag.name)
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

	return splitHolders(uniqueMoves(moves))
}

// splitHolders replaces each move of a directory that holds the source of
// another move with the moves of the directory's entries, but for those that
// move on their own, so that no move takes what another moves elsewhere: the
// logs of a run of another DAG, kept in a directory of logs that both names
// share or inside one that the run's DAG set.
func splitHolders(moves []move) ([]move, error) {
	sources := make(map[string]bool, len(moves))
	holders := make(map[string]bool)
	for _, mv := range moves {
		key := planKey(mv.From)
		sources[key] = true
		for parent := filepath.Dir(key); parent != key; key, parent = parent, filepath.Dir(parent) {
			holders[parent] = true
		}
	}
	var split []move
	var add func(mv move) error
	add = func(mv move) error {
		if !holders[planKey(mv.From)] {
			split = append(split, mv)
			return nil
		}
		entries, err := os.ReadDir(mv.From)
		if err != nil {
			return fmt.Errorf("plan the migration: %w", err)
		}
		for _, entry := range entries {
			from := filepath.Join(mv.From, entry.Name())
			if sources[planKey(from)] {
				continue
			}
			if err := add(move{From: from, To: filepath.Join(mv.To, entry.Name())}); err != nil {
				return err
			}
		}
		return nil
	}
	for _, mv := range moves {
		if err := add(mv); err != nil {
			return nil, err
		}
	}
	return split, nil
}

// runPlacement is where placeRuns places the runs of the default namespace's
// store.
type runPlacement struct {
	// split holds, by planKey of its name, each run directory some of whose
	// runs go elsewhere than the directory, so that its runs go one by one.
	split map[string]bool
	// moves are the runs of split that leave the default namespace.
	moves []persisfile.DAGRunMove
	// unsettled counts, by DAG name, the runs that stay in the default
	// namespace although they carry a workspace label.
	unsettled map[string]int
}

// placeRuns places each run in runsDir, the runs of the default namespace's
// store, by the labels of its latest attempt, as v2 showed it: a run whose
// labels name a workspace of paths goes to that workspace's namespace, and
// any other run goes to the namespace of the workspace that owners gives its
// directory, or stays in the default namespace. The runs of a directory that
// all go to its owner's namespace are left to move with the directory, and a
// run whose latest attempt cannot be read moves only that way. It writes
// nothing.
func placeRuns(
	ctx context.Context, runsDir string, paths map[string]config.NamespacePaths, owners map[string]string,
) (runPlacement, error) {
	workspaces := slices.Collect(maps.Keys(paths))
	byRunLabels := func(labels []string) (config.NamespacePaths, bool) {
		ws, ok := workspace.WorkspaceNameFromLabels(ir.NewLabels(labels))
		to, found := paths[workspaceOfLabel(workspaces, ws)]
		return to, ok && found
	}
	placement := runPlacement{split: make(map[string]bool), unsettled: make(map[string]int)}
	dirs, err := fileutil.ReadDir(runsDir)
	if errors.Is(err, fs.ErrNotExist) {
		return placement, nil
	}
	if err != nil {
		return runPlacement{}, err
	}
	for _, dir := range dirs {
		runs, err := persisfile.DAGRuns(ctx, runsDir, dir.Name())
		if err != nil {
			return runPlacement{}, err
		}
		key := planKey(dir.Name())
		// A directory without an owner keeps the runs that no label places.
		owner, owned := paths[owners[key]]
		place := func(run persisfile.DAGRun) (config.NamespacePaths, bool) {
			if to, ok := byRunLabels(run.Labels); ok {
				return to, true
			}
			return owner, owned
		}
		split := false
		for _, run := range runs {
			to, ok := place(run)
			switch {
			case !ok && ir.NewLabels(run.Labels).HasKey(workspaceLabel):
				placement.unsettled[run.Name]++
			case ok && (!owned || to.StateDir != owner.StateDir):
				split = true
			}
		}
		if !split {
			continue
		}
		placement.split[key] = true
		for _, run := range runs {
			if to, ok := place(run); ok {
				placement.moves = append(placement.moves, persisfile.DAGRunMove{Run: run, To: to})
			}
		}
	}
	return placement, nil
}

// runOwners returns, by planKey of the name of a run directory in runsDir,
// the workspace whose namespace gets the runs of the directory that no label
// places: that of the DAGs whose name keys it, when they are of one workspace
// and each is sure to be the DAG its runs ran as.
func runOwners(dags []scannedDAG, runsDir string) map[string]string {
	runDir := func(name string) string { return filedagrun.DAGDirName(runsDir, name) }
	owners := make(map[string]string)
	for key, workspaces := range groupOwners(dags, func(dag scannedDAG) string { return runDir(dag.name) }) {
		if len(workspaces) == 1 {
			owners[key] = workspaces[0]
		}
	}
	for _, dag := range dags {
		if dag.unsure() {
			delete(owners, planKey(runDir(dag.name)))
		}
	}
	return owners
}

// sharedNameItems returns the attention item of each DAG name, among dags,
// whose runs DAGs of more than one namespace keep in one directory of the
// stores on from, and of each DAG file name that files of more than one
// namespace share. names gives the name of each workspace's namespace.
func sharedNameItems(dags []scannedDAG, names map[string]string, from config.NamespacePaths) []attentionItem {
	namespaceOf := func(ws string) string {
		if ws == "" {
			return namespace.DefaultName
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
			items = append(items, sharedItem(attentionSharedName, dag.name, owners, namespaceOf))
		}
	}
	seen = make(map[string]bool)
	for _, dag := range dags {
		key := planKey(dag.fileName)
		if owners := fileOwners[key]; dag.fileName != "" && len(owners) > 1 && !seen[key] {
			seen[key] = true
			items = append(items, sharedItem(attentionSharedFileName, dag.fileName, owners, namespaceOf))
		}
	}
	return items
}

// fileStateOwners returns, by planKey of a file name, the workspace whose
// namespace gets the state v2 keeps by that file name, "" for the default
// namespace. Files of one name in several namespaces, which only recursive
// discovery finds, leave it in the default namespace when it has such a file,
// else give it to the namespace of the one whose path sorts first, as dags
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
// workspaces of the DAGs with that key, "" for the default namespace, in the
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
func sharedItem(kind, name string, owners []string, namespaceOf func(string) string) attentionItem {
	namespaces := make([]string, 0, len(owners))
	for _, ws := range owners {
		namespaces = append(namespaces, namespaceOf(ws))
	}
	slices.Sort(namespaces)
	return attentionItem{Kind: kind, DAG: name, Namespaces: namespaces}
}

// copySuspendFlag copies the suspend flag of the default namespace's stores
// on from to the stores on to, unless to holds it already.
func copySuspendFlag(from, to config.NamespacePaths, flag string) error {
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

// copySchedulerState gives the namespace of each workspace in to from's last
// tick, and the scheduler watermarks and saved catch-up slots that the stores
// on from keep for the DAG names names gives it, so its schedules go on from
// where v2 left them instead of replaying their catch-up windows. v2 keeps
// them for every DAG in shared records, so they are copied; the default
// namespace drops its copies once it has no DAG of the name. What the namespace
// has already, as from an earlier attempt, is kept.
func copySchedulerState(ctx context.Context, from config.NamespacePaths, to map[string]config.NamespacePaths, names map[string][]string) error {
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
func schedulerStateStore(p config.NamespacePaths) *store.SchedulerStateStore {
	return store.NewSchedulerStateStore(persisfile.NewNamespaceBackend(p).Collection(persis.CollectionSchedulerState))
}

func appendMoves(moves []move, paths []persisfile.DAGStatePath) []move {
	for _, path := range paths {
		moves = append(moves, move{From: path.From, To: path.To})
	}
	return moves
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
func keysOwnState(from config.NamespacePaths, name string) bool {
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
// another file system, as version 2 kept the default namespace's: the
// directory of to becomes a link to a directory beside the default
// namespace's in the link's target, so the state moves by rename. Where the
// link cannot be made, as on Windows without the privilege to create
// symbolic links, the directory stays plain and the state is copied. A
// link that an attempt killed partway left is completed, or made again when
// it leads nowhere; any other directory of to that exists is left as it is.
func linkStateRoots(
	ctx context.Context, from, to config.NamespacePaths, name string, sameFileSystem func(a, b string) (bool, error),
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
		if filepath.Base(real) == namespace.DefaultName && filepath.Base(filepath.Dir(real)) == setApartDirName {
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
			logger.Warn(ctx, "Copying a namespace's state off the disk a link leads to, since the link cannot be made; "+
				"on Windows, creating symbolic links needs Developer Mode or an elevated process",
				tag.Name(name), tag.Path(root.To), tag.Error(err))
		}
	}
	return nil
}

// needsLink reports whether path, the directory of a namespace's store, is to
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
