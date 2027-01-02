// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package migration

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v3/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v3/internal/persis/file/discovery"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/secret"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
)

// dagu migrate undo gives the data that the update from v2 changed back to
// v2, with what v3 made of it since; dagu migrate redo lets the next start
// update it again:
//
//	<data_dir>/migration/
//	├── before-v3/      the copy of v2's settings that the update saved
//	├── status.json     phase undoing while the data goes back, then undone
//	└── undone-<time>/  what has no place in v2, under the path it had
const (
	// undoInstallingFileName lists each move by copy to another file system,
	// by its source and destination, before the copy takes its name.
	undoInstallingFileName = "undo-installing.log"
	asideDirPrefix         = "undone-"
	asideTimeLayout        = "20060102-150405"
	// runTimeLayout is the time that the name of a run's directory holds.
	runTimeLayout = "20060102_150405Z"
)

const (
	// lockWait is how long undo and redo wait for the migration lock. A
	// process judges the lock of a killed one stale only once it has watched
	// the lock go unrenewed for lockStaleThreshold, so the wait lasts a few
	// polls longer.
	lockWait = lockStaleThreshold + 5*pollInterval
	// phaseWaitingForLock waits while another process holds the migration
	// lock.
	phaseWaitingForLock Phase = "waiting-for-lock"
)

// undoStatus is what status.json holds while the data goes back, and after.
type undoStatus struct {
	Phase Phase `json:"phase"`
	// Aside names the folder of the journal directory that holds what has
	// no place in v2.
	Aside string `json:"aside,omitempty"`
	// UndoneAt is when the data went back, in UTC, once it has.
	UndoneAt time.Time `json:"undoneAt,omitzero"`
}

// Undo gives the data of one paths.data_dir back to v2, and Redo lets v3
// update it again. Progress may be called while Run or Redo runs.
type Undo struct {
	cfg *config.Config
	m   *Migrator
	// held fences each change while Run holds the migration lock.
	held func() error
	// aside is the folder that holds what has no place in v2.
	aside string
	// installed holds, by moveKey, each move that the journal records a copy
	// of.
	installed map[string]bool

	mu       sync.Mutex
	progress Progress
}

// UndoPlan is what Run gives back to v2, and what it sets aside.
type UndoPlan struct {
	// Done reports that the data went back already.
	Done bool
	// UpdatedAt is when the update saved the copy of v2's settings.
	UpdatedAt time.Time
	// Runs counts the runs that go back, RunsSince those made since the
	// update.
	Runs, RunsSince int
	// Secrets names each secret that changed since the update.
	Secrets []string
	// Namespaces are the namespaces that v2 has no place for.
	Namespaces []AsideNamespace
	// DAGDirs are the DAG directories of namespaces that hold DAG files,
	// which v2 does not load.
	DAGDirs []string
	// Disabled names each account that has no role in the default
	// namespace, whose DAGs v2 shows every account.
	Disabled []string
}

// AsideNamespace is a namespace whose state goes aside.
type AsideNamespace struct {
	Name string
	Runs int
}

// NewUndo returns the Undo of cfg's paths.data_dir. services lists the live
// schedulers and coordinators.
func NewUndo(cfg *config.Config, services serviceregistry.ServiceRegistry) *Undo {
	return &Undo{cfg: cfg, m: New(cfg, services, Runs{})}
}

// Progress returns how far Run or Redo has come.
func (u *Undo) Progress() Progress {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.progress
}

// Plan returns what Run would give back and set aside. It changes nothing on
// disk, and fails as Run does when the data cannot go back.
func (u *Undo) Plan(ctx context.Context) (*UndoPlan, error) {
	status, restore, err := u.check()
	if err != nil {
		return nil, err
	}
	if status.Phase == phaseUndone {
		return &UndoPlan{Done: true}, nil
	}
	if err := u.refuseActive(ctx); err != nil {
		return nil, err
	}
	known, other, err := u.namespaces(ctx)
	if err != nil {
		return nil, err
	}
	plan := &UndoPlan{UpdatedAt: restore.CreatedAt}
	for i, ns := range slices.Concat(known, other) {
		paths, err := persisfile.NamespaceStorePaths(u.cfg, ns.Name)
		if err != nil {
			return nil, err
		}
		runs, err := matchDirs(paths.DAGRunsDir, runLayout)
		if err != nil {
			return nil, err
		}
		// The first of known is the default namespace, whose DAG directory
		// v2 loads.
		if i > 0 && u.holdsDAGFiles(ns.Name, paths.DAGsDir) {
			plan.DAGDirs = append(plan.DAGDirs, paths.DAGsDir)
		}
		if i >= len(known) {
			plan.Namespaces = append(plan.Namespaces, AsideNamespace{Name: ns.Name, Runs: len(runs)})
			continue
		}
		plan.Runs += len(runs)
		for _, run := range runs {
			name := strings.TrimPrefix(filepath.Base(run), filedagrun.DAGRunDirPrefix)
			if len(name) < len(runTimeLayout) {
				continue
			}
			if at, err := time.Parse(runTimeLayout, name[:len(runTimeLayout)]); err == nil && at.After(restore.CreatedAt) {
				plan.RunsSince++
			}
		}
		secrets, err := changedSecrets(ctx, paths, restore.CreatedAt)
		if err != nil {
			return nil, err
		}
		for _, ref := range secrets {
			if i > 0 {
				ref = ns.Name + "/" + ref
			}
			plan.Secrets = append(plan.Secrets, ref)
		}
	}
	changes, err := u.accountChanges(ctx, known)
	if err != nil {
		return nil, err
	}
	for _, c := range changes {
		if c.disable {
			plan.Disabled = append(plan.Disabled, c.name)
		}
	}
	return plan, nil
}

// Run gives the data back to v2 and returns the folder of what has no place
// there, or "" when all has. A run that a killed process left resumes where
// it stopped, once the lock that process left is stale. It fails, changing
// nothing, while a scheduler, coordinator, server, or run on this computer
// uses the data, and while a live process holds the migration lock.
func (u *Undo) Run(ctx context.Context) (string, error) {
	if err := u.lock(ctx); err != nil {
		return "", err
	}
	held, stop := u.m.keepLock(ctx)
	u.held = held
	defer func() {
		u.held = nil
		stop()
		_ = u.m.lock.Unlock()
	}()

	status, restore, err := u.check()
	if err != nil {
		return "", err
	}
	if status.Phase != phaseUndone {
		if err := u.refuseActive(ctx); err != nil {
			return "", err
		}
		if status.Phase != phaseUndoing {
			status = undoStatus{Phase: phaseUndoing, Aside: asideDirPrefix + u.m.now().UTC().Format(asideTimeLayout)}
			if err := u.writeStatus(status); err != nil {
				return "", err
			}
		}
		u.aside = u.m.journal.path(status.Aside)
		if err := u.giveBack(ctx, restore); err != nil {
			return "", err
		}
		if err := u.writeStatus(undoStatus{Phase: phaseUndone, Aside: status.Aside, UndoneAt: u.m.now().UTC()}); err != nil {
			return "", err
		}
	}
	// The copy goes once the data is back.
	for _, name := range []string{restorePointDirName, undoInstallingFileName} {
		if err := held(); err != nil {
			return "", err
		}
		if err := fileutil.RemoveAll(u.m.journal.path(name)); err != nil {
			return "", err
		}
	}
	aside := u.m.journal.path(status.Aside)
	if found, err := exists(aside); err != nil || !found {
		return "", err
	}
	return aside, nil
}

// Redo lets the next start update the data, which Run gave back to v2, to
// v3 again; that start saves a new copy of v2's settings. It waits for the
// migration lock as Run does.
func (u *Undo) Redo(ctx context.Context) error {
	if err := u.lock(ctx); err != nil {
		return err
	}
	held, stop := u.m.keepLock(ctx)
	defer func() {
		stop()
		_ = u.m.lock.Unlock()
	}()
	var status undoStatus
	switch found, err := u.m.journal.readJSON(statusFileName, &status); {
	case err != nil:
		return err
	case found && status.Phase == phaseUndoing:
		return fmt.Errorf("the data in %s is still going back to Dagu v2; to finish, run: dagu migrate undo", u.cfg.Paths.DataDir)
	case !found || status.Phase != phaseUndone:
		return fmt.Errorf("the data in %s did not go back to Dagu v2, so there is nothing to redo", u.cfg.Paths.DataDir)
	}
	for _, name := range []string{restorePointDirName, undoInstallingFileName, statusFileName} {
		if err := held(); err != nil {
			return err
		}
		if err := fileutil.RemoveAll(u.m.journal.path(name)); err != nil {
			return err
		}
	}
	return nil
}

// lock takes the migration lock. While another process holds it, lock
// waits up to lockWait to take over the lock of a killed process. It says
// why it cannot take the lock once the wait is over, and once a live
// process frees it: that process may have changed the data since the plan,
// and a run it starts may not be visible yet.
func (u *Undo) lock(ctx context.Context) error {
	ticks, stop := u.m.pollTicks()
	defer stop()
	deadline := u.m.now().Add(lockWait)
	u.m.tookOver = false
	waited := false
	for {
		err := u.m.lock.TryLock()
		if err == nil && (!waited || u.m.tookOver) {
			u.setProgress(Progress{Phase: phaseStarting})
			return nil
		}
		if err == nil {
			// A live process freed the lock.
			_ = u.m.lock.Unlock()
			break
		}
		if !errors.Is(err, dirlock.ErrLockConflict) {
			return fmt.Errorf("take the migration lock: %w", err)
		}
		if !u.m.now().Before(deadline) {
			break
		}
		u.setProgress(Progress{Phase: phaseWaitingForLock})
		if err := waitTick(ctx, ticks); err != nil {
			return err
		}
		waited = true
	}
	return fmt.Errorf("another Dagu process changes the data in %s; try again once it is done", u.m.dataDir)
}

// check returns the status and the copy of v2's settings, or an error that
// says why the data cannot go back.
func (u *Undo) check() (undoStatus, restoreFile, error) {
	dataDir := u.cfg.Paths.DataDir
	var status undoStatus
	found, err := u.m.journal.readJSON(statusFileName, &status)
	switch {
	case err != nil:
		return undoStatus{}, restoreFile{}, err
	case !found:
		return undoStatus{}, restoreFile{}, fmt.Errorf("the data in %s was never updated to Dagu v3, so nothing goes back to v2", dataDir)
	case status.Phase == phaseUndone:
		return status, restoreFile{}, nil
	}
	restore, found, err := readRestore(u.m.journal)
	if err != nil {
		return undoStatus{}, restoreFile{}, err
	}
	if !found || (status.Phase == phaseDone && u.m.now().After(restore.CreatedAt.Add(restorePointLifetime))) {
		return undoStatus{}, restoreFile{}, fmt.Errorf("the data in %s cannot go back to Dagu v2: "+
			"the copy of the v2 settings that the update saved is gone, since it is kept for 30 days", dataDir)
	}
	return status, restore, nil
}

func (u *Undo) writeStatus(status undoStatus) error {
	if err := u.held(); err != nil {
		return err
	}
	return u.m.journal.writeJSON(statusFileName, status)
}

// namespaces returns the default namespace and each one made from a v2
// workspace, in that order, which v2 has places for, and every other one.
func (u *Undo) namespaces(ctx context.Context) (known, other []namespace.Namespace, err error) {
	list, err := namespaceregistry.New(u.cfg.Paths.DataDir).List(ctx)
	if err != nil {
		return nil, nil, err
	}
	known = []namespace.Namespace{{Name: namespace.DefaultName}}
	for _, ns := range list {
		switch {
		case strings.EqualFold(ns.Name, namespace.DefaultName):
			known[0] = ns
		case ns.MigratedFrom != "" && !ns.Deleting:
			known = append(known, ns)
		default:
			other = append(other, ns)
		}
	}
	slices.SortFunc(known[1:], func(a, b namespace.Namespace) int { return strings.Compare(a.Name, b.Name) })
	return known, other, nil
}

// giveBack makes each step of Run, each of which a later run makes again.
func (u *Undo) giveBack(ctx context.Context, restore restoreFile) error {
	installed, err := fileutil.ReadFile(u.m.journal.path(undoInstallingFileName))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	u.installed = make(map[string]bool)
	for line := range bytes.Lines(installed) {
		u.installed[string(bytes.TrimSpace(line))] = true
	}
	known, _, err := u.namespaces(ctx)
	if err != nil {
		return err
	}
	changes, err := u.accountChanges(ctx, known)
	if err != nil {
		return err
	}
	for _, c := range changes {
		if err := u.held(); err != nil {
			return err
		}
		if err := c.apply(ctx); err != nil {
			return fmt.Errorf("give %s the access of v2: %w", c.name, err)
		}
	}
	if err := u.mergeSchedulerState(ctx, known); err != nil {
		return fmt.Errorf("give the scheduler state back to v2: %w", err)
	}

	type step struct{ from, to string }
	var steps []step
	// recordDirs hold the record of a namespace, and schedulerDirs the
	// scheduler's own records beside those of single DAGs.
	var recordDirs, schedulerDirs []string
	for i, ns := range known {
		dirs, err := u.stateDirs(ns, i == 0)
		if err != nil {
			return err
		}
		for _, dir := range dirs {
			steps = append(steps, step{dir.Dir, dir.V2})
		}
		paths, _ := persisfile.NamespaceStorePaths(u.cfg, ns.Name)
		recordDirs = append(recordDirs, paths.RecordDirs...)
		schedulerDirs = append(schedulerDirs, persisfile.NamespaceCollectionDir(paths, persis.CollectionSchedulerState))
		if err := u.giveConnectionsWorkspace(ctx, paths, cmp.Or(ns.MigratedFrom, secret.GlobalWorkspace)); err != nil {
			return fmt.Errorf("give the connections of namespace %s back to v2: %w", ns.Name, err)
		}
	}
	// The stores of the copy come back as v2 left them, in place of what
	// the namespaces hold now, which goes aside with what is left of them.
	for _, s := range restore.Stores {
		if s.Copy != "" {
			steps = append(steps, step{u.m.journal.path(filepath.Join(restorePointDirName, s.Copy)), s.Path})
		}
	}
	keep := func(from, to string) bool {
		if filepath.Base(from) == recordFile && slices.Contains(recordDirs, filepath.Dir(from)) {
			return true
		}
		if slices.Contains(schedulerDirs, filepath.Dir(from)) {
			if info, err := os.Lstat(from); err == nil && info.Mode().IsRegular() {
				return true
			}
		}
		copied := strings.HasPrefix(from, u.m.journal.path(restorePointDirName)+string(filepath.Separator))
		return !copied && slices.ContainsFunc(restore.Stores, func(s restoreStore) bool {
			return planKey(to) == planKey(s.Path) || inside(to, s.Path)
		})
	}
	u.setProgress(Progress{Phase: phaseMoving, Total: len(steps) + 1})
	for i, s := range steps {
		if err := u.join(ctx, s.from, s.to, keep); err != nil {
			return err
		}
		u.setProgress(Progress{Phase: phaseMoving, Moved: i + 1, Total: len(steps) + 1})
	}
	if err := u.returnQueuedRuns(ctx, known); err != nil {
		return fmt.Errorf("give the queued runs back to v2: %w", err)
	}
	return u.sweep(ctx)
}

// stateDirs returns the directories of ns's state, each paired with where v2
// keeps it. Run events, and what the monitors notified of them, go back
// only from the default namespace, as v2 has one store of them, and every
// other namespace's could notify again what v3 notified.
func (u *Undo) stateDirs(ns namespace.Namespace, isDefault bool) ([]persisfile.V2StateDir, error) {
	paths, err := persisfile.NamespaceStorePaths(u.cfg, ns.Name)
	if err != nil {
		return nil, err
	}
	workspace := cmp.Or(ns.MigratedFrom, secret.GlobalWorkspace)
	all := slices.Concat(persisfile.NamespaceV2StateDirs(u.cfg, paths), persisfile.WorkspaceConnectionDirs(u.cfg, workspace, paths))
	var apart []string
	if !isDefault {
		settings := persisfile.NamespaceSettings{Paths: paths}
		apart = []string{paths.EventStoreDir, settings.NotificationStateFile(), settings.IncidentStateFile()}
	}
	var dirs []persisfile.V2StateDir
	for _, dir := range all {
		// v2's legacy suspend flags share a store with its others, which
		// take them all.
		taken := slices.ContainsFunc(dirs, func(d persisfile.V2StateDir) bool { return d.Dir == dir.Dir })
		if !taken && !slices.Contains(apart, dir.Dir) {
			dirs = append(dirs, dir)
		}
	}
	return dirs, nil
}

// join gives what from holds to to, where v2 keeps it: what v2 has no entry
// of goes there whole, and the entries of a directory that v2 has too are
// joined one by one. An entry that v2 holds already stays, and from's goes
// aside. keep leaves an entry where it is.
func (u *Undo) join(ctx context.Context, from, to string, keep func(from, to string) bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if keep(from, to) {
		return nil
	}
	info, err := os.Stat(from)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	have, err := os.Stat(to)
	switch {
	case errors.Is(err, fs.ErrNotExist) || u.installed[moveKey(from, to)]:
		return u.move(ctx, from, to)
	case err != nil:
		return err
	case !info.IsDir() || !have.IsDir():
		return u.setAside(ctx, from)
	}
	entries, err := os.ReadDir(from)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := u.join(ctx, filepath.Join(from, entry.Name()), filepath.Join(to, entry.Name()), keep); err != nil {
			return err
		}
	}
	return u.removeEmpty(from)
}

// setAside moves path to the folder of what has no place in v2, under its
// absolute path, a volume name without its colon. A directory joins what
// went aside from it before.
func (u *Undo) setAside(ctx context.Context, path string) error {
	volume := filepath.VolumeName(path)
	to := filepath.Join(u.aside, strings.Trim(strings.ReplaceAll(volume, ":", ""), `\/`), path[len(volume):])
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if have, err := os.Lstat(to); err != nil || !info.IsDir() || !have.IsDir() || u.installed[moveKey(path, to)] {
		return u.move(ctx, path, to)
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := u.setAside(ctx, filepath.Join(path, entry.Name())); err != nil {
			return err
		}
	}
	return u.removeEmpty(path)
}

func (u *Undo) move(ctx context.Context, from, to string) error {
	key := moveKey(from, to)
	install := installRecord{
		recorded: u.installed[key],
		record: func() error {
			path := u.m.journal.path(undoInstallingFileName)
			if err := fileutil.AppendLines(path, filePerm, []byte(key)); err != nil {
				return err
			}
			if err := syncFile(path); err != nil {
				return err
			}
			u.installed[key] = true
			return fileutil.SyncDir(u.m.journal.dir)
		},
	}
	if err := u.m.mover.move(ctx, move{From: from, To: to}, install, u.held); err != nil {
		return fmt.Errorf("move %s to %s: %w", from, to, err)
	}
	return nil
}

// moveKey names the move from from to to in the journal of copies, so that
// a copy counts only for its own source.
func moveKey(from, to string) string {
	key, _ := json.Marshal([2]string{from, to})
	return string(key)
}

// removeEmpty removes dir once it is empty. A link goes with the empty
// directory it leads to, and with the folder of namespaces that held it
// once that is empty too.
func (u *Undo) removeEmpty(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	_, link, err := readLink(dir, info.Mode())
	if err != nil {
		return err
	}
	target := dir
	if link {
		if target, err = realPath(dir); err != nil {
			return err
		}
	}
	if entries, err := os.ReadDir(target); err != nil || len(entries) > 0 {
		return err
	}
	if err := u.held(); err != nil {
		return err
	}
	if err := fileutil.Remove(target); err != nil {
		return err
	}
	if !link {
		return nil
	}
	if err := fileutil.Remove(dir); err != nil {
		return err
	}
	if parent := filepath.Dir(target); filepath.Base(parent) == setApartDirName {
		if entries, err := os.ReadDir(parent); err == nil && len(entries) == 0 {
			return fileutil.Remove(parent)
		}
	}
	return nil
}

// sweep sets aside what v2 has no place for: what is left of the state of
// namespaces, the namespace registry, the server-wide queues, and the
// journal of the update.
func (u *Undo) sweep(ctx context.Context) error {
	dataDir := u.cfg.Paths.DataDir
	for _, root := range slices.Concat([]string{dataDir}, legacySetApartRoots(u.cfg)) {
		dir := filepath.Join(root, statesDir)
		entries, err := os.ReadDir(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			if err := u.setAside(ctx, filepath.Join(dir, entry.Name())); err != nil {
				return err
			}
		}
		if err := u.removeEmpty(dir); err != nil {
			return err
		}
	}
	for _, path := range []string{
		filepath.Join(dataDir, registryFile),
		filepath.Join(dataDir, removalDir),
		persisfile.SharedQueueDir(u.cfg.Paths),
		u.m.journal.path(planFileName),
		u.m.journal.path(movedFileName),
		u.m.journal.path(installingFileName),
		u.m.journal.path(reportFileName),
	} {
		if err := u.setAside(ctx, path); err != nil {
			return err
		}
	}
	u.setProgress(Progress{Phase: phaseDone})
	return nil
}

func (u *Undo) setProgress(p Progress) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.progress = p
}

// undoActiveError refuses to give the data back while Dagu uses it.
type undoActiveError struct {
	dataDir string
	active  []string
	desktop bool
}

func (e *undoActiveError) Error() string {
	what := "Stop it, then try again."
	if e.desktop {
		what = "Stop Dagu in Dagu Desktop, then try again."
	}
	return fmt.Sprintf("Dagu still uses the data in %s: %s.\n%s", e.dataDir, shortList(e.active), what)
}

// refuseActive returns an *undoActiveError that names each live scheduler
// and coordinator, each server on this computer, and each run whose process
// is live, or nil when there is none.
func (u *Undo) refuseActive(ctx context.Context) error {
	var active []string
	if u.m.services != nil {
		live, err := u.m.liveV2(ctx)
		if err != nil {
			return err
		}
		active = append(active, live...)
	}
	host, _ := os.Hostname()
	servers, err := discovery.Shared(u.cfg.Paths.DataDir).RunningOn(host)
	if err != nil {
		return fmt.Errorf("list the servers on this computer: %w", err)
	}
	for _, s := range servers {
		active = append(active, fmt.Sprintf("server process %d on %s", s.PID, s.Host))
	}
	known, other, err := u.namespaces(ctx)
	if err != nil {
		return err
	}
	// A run of v2 started on the updated data writes where v2 keeps them.
	procDirs := []string{u.cfg.Paths.ProcDir}
	for _, ns := range slices.Concat(known, other) {
		for _, pathsOf := range []func(string) (config.NamespacePaths, error){u.cfg.NamespacePaths, u.cfg.LibraryPaths} {
			paths, err := pathsOf(ns.Name)
			if err != nil {
				return err
			}
			procDirs = append(procDirs, paths.ProcDir)
		}
	}
	runs, err := liveRuns(ctx, u.cfg, procDirs)
	if err != nil {
		return err
	}
	for _, run := range runs {
		active = append(active, "run "+run)
	}
	if len(active) == 0 {
		return nil
	}
	slices.Sort(active)
	return &undoActiveError{dataDir: u.cfg.Paths.DataDir, active: active, desktop: u.cfg.Desktop != nil}
}

// changedSecrets returns the ref of each secret of the stores on paths that
// was made before since and got a new value after it.
func changedSecrets(ctx context.Context, paths config.NamespacePaths, since time.Time) ([]string, error) {
	records, err := listRecords(ctx, persisfile.NewNamespaceBackend(paths).Collection(persis.CollectionSecrets))
	if err != nil {
		return nil, err
	}
	var refs []string
	for _, rec := range records {
		s, err := decodeSecret(rec)
		if err != nil {
			continue
		}
		rotated := s.Secret.LastRotatedAt != nil && s.Secret.LastRotatedAt.After(since)
		if s.Secret.CreatedAt.Before(since) && rotated {
			refs = append(refs, s.Secret.Ref)
		}
	}
	slices.Sort(refs)
	return refs, nil
}

// holdsDAGFiles reports whether dir, the DAG directory of the namespace
// name, holds a DAG file.
func (u *Undo) holdsDAGFiles(name, dir string) bool {
	base, _ := u.cfg.NamespaceBaseConfig(name)
	entries, _ := os.ReadDir(dir)
	return slices.ContainsFunc(entries, func(entry fs.DirEntry) bool {
		ext := filepath.Ext(entry.Name())
		return !entry.IsDir() && (ext == ".yaml" || ext == ".yml") && filepath.Join(dir, entry.Name()) != base
	})
}
