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

	"github.com/dagucloud/dagu/v3/internal/auth"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/dirlock"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	filedagrun "github.com/dagucloud/dagu/v3/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v3/internal/persis/file/discovery"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/persis/store"
	"github.com/dagucloud/dagu/v3/internal/schedulerstate"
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
	restorePointDirName = "before-v3"
	restoreFileName     = "restore.json"
	// restorePointLifetime is how long the update keeps the copy.
	restorePointLifetime = 30 * 24 * time.Hour
	// undoInstallingFileName lists the destination of each copy to another
	// file system, before the copy takes its name.
	undoInstallingFileName = "undo-installing.log"
	asideDirPrefix         = "undone-"
	asideTimeLayout        = "20060102-150405"
	// runTimeLayout is the time that the name of a run's directory holds.
	runTimeLayout = "20060102_150405Z"
)

const (
	phaseUndoing Phase = "undoing"
	phaseUndone  Phase = "undone"
)

// restoreFile is what restore.json holds.
type restoreFile struct {
	CreatedAt time.Time      `json:"createdAt"`
	Stores    []restoreStore `json:"stores"`
}

// restoreStore is a store as v2 left it.
type restoreStore struct {
	// Path is where v2 keeps the store.
	Path string `json:"path"`
	// Copy is the path of the copy relative to before-v3/, or empty when
	// nothing was at Path.
	Copy string `json:"copy,omitempty"`
}

// undoStatus is what status.json holds while the data goes back, and after.
type undoStatus struct {
	Phase Phase `json:"phase"`
	// Aside names the folder of the journal directory that holds what has
	// no place in v2.
	Aside string `json:"aside,omitempty"`
}

// Undo gives the data of one paths.data_dir back to v2. Progress may be
// called while Run runs.
type Undo struct {
	cfg *config.Config
	m   *Migrator
	// held fences each change while Run holds the migration lock.
	held func() error
	// aside is the folder that holds what has no place in v2.
	aside string
	// installed holds each destination that the journal records a copy to.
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
	// Deleting reports a namespace made from a v2 workspace whose delete is
	// in progress; any other was created since the update.
	Deleting bool
	Runs     int
}

// NewUndo returns the Undo of cfg's paths.data_dir. services lists the live
// schedulers and coordinators.
func NewUndo(cfg *config.Config, services serviceregistry.ServiceRegistry) *Undo {
	return &Undo{cfg: cfg, m: New(cfg, services, Runs{})}
}

// Progress returns how far Run has come.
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
	for _, ns := range known {
		paths, err := persisfile.NamespaceStorePaths(u.cfg, ns.Name)
		if err != nil {
			return nil, err
		}
		runs, err := matchDirs(paths.DAGRunsDir, runLayout)
		if err != nil {
			return nil, err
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
			if ns.MigratedFrom != "" {
				ref = ns.Name + "/" + ref
			}
			plan.Secrets = append(plan.Secrets, ref)
		}
		if ns.MigratedFrom != "" && u.holdsDAGFiles(ns.Name, paths.DAGsDir) {
			plan.DAGDirs = append(plan.DAGDirs, paths.DAGsDir)
		}
	}
	for _, ns := range other {
		paths, err := persisfile.NamespaceStorePaths(u.cfg, ns.Name)
		if err != nil {
			return nil, err
		}
		runs, err := matchDirs(paths.DAGRunsDir, runLayout)
		if err != nil {
			return nil, err
		}
		plan.Namespaces = append(plan.Namespaces, AsideNamespace{Name: ns.Name, Deleting: ns.MigratedFrom != "", Runs: len(runs)})
		if u.holdsDAGFiles(ns.Name, paths.DAGsDir) {
			plan.DAGDirs = append(plan.DAGDirs, paths.DAGsDir)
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
// it stopped. It
// fails, changing nothing, while a scheduler, coordinator, server, or run
// on this computer uses the data, and while another process holds the
// migration lock.
func (u *Undo) Run(ctx context.Context) (string, error) {
	if err := u.m.lock.TryLock(); err != nil {
		if errors.Is(err, dirlock.ErrLockConflict) {
			return "", fmt.Errorf("another Dagu process changes the data in %s; try again once it is done", u.cfg.Paths.DataDir)
		}
		return "", fmt.Errorf("take the migration lock: %w", err)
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
		if err := u.writeStatus(undoStatus{Phase: phaseUndone, Aside: status.Aside}); err != nil {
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

// Redo lets the next start update the data of cfg, which dagu migrate undo
// gave back to v2, to v3 again; that start saves a new copy of v2's
// settings.
func Redo(cfg *config.Config) error {
	m := New(cfg, nil, Runs{})
	if err := m.lock.TryLock(); err != nil {
		if errors.Is(err, dirlock.ErrLockConflict) {
			return fmt.Errorf("another Dagu process changes the data in %s; try again once it is done", cfg.Paths.DataDir)
		}
		return fmt.Errorf("take the migration lock: %w", err)
	}
	defer func() { _ = m.lock.Unlock() }()
	var status undoStatus
	switch found, err := m.journal.readJSON(statusFileName, &status); {
	case err != nil:
		return err
	case found && status.Phase == phaseUndoing:
		return fmt.Errorf("the data in %s is still going back to Dagu v2; to finish, run: dagu migrate undo", cfg.Paths.DataDir)
	case !found || status.Phase != phaseUndone:
		return fmt.Errorf("the data in %s did not go back to Dagu v2, so there is nothing to redo", cfg.Paths.DataDir)
	}
	for _, name := range []string{restorePointDirName, undoInstallingFileName, statusFileName} {
		if err := fileutil.RemoveAll(m.journal.path(name)); err != nil {
			return err
		}
	}
	return nil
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
	case status.Phase != phaseDone && status.Phase != phaseUndoing:
		return undoStatus{}, restoreFile{}, fmt.Errorf("the update of the data in %s to Dagu v3 is not finished; start Dagu to finish it, then try again", dataDir)
	}
	var restore restoreFile
	found, err = u.m.journal.readJSON(filepath.Join(restorePointDirName, restoreFileName), &restore)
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
	case errors.Is(err, fs.ErrNotExist) || u.installed[to]:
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
	if have, err := os.Lstat(to); err != nil || !info.IsDir() || !have.IsDir() || u.installed[to] {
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
	install := installRecord{
		recorded: u.installed[to],
		record: func() error {
			path := u.m.journal.path(undoInstallingFileName)
			if err := fileutil.AppendLines(path, filePerm, []byte(to)); err != nil {
				return err
			}
			if err := syncFile(path); err != nil {
				return err
			}
			u.installed[to] = true
			return fileutil.SyncDir(u.m.journal.dir)
		},
	}
	if err := u.m.mover.move(ctx, move{From: from, To: to}, install, u.held); err != nil {
		return fmt.Errorf("move %s to %s: %w", from, to, err)
	}
	return nil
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

// accountChange gives an account the access that v2 reads: its role in each
// namespace made from a workspace as its role in that workspace, and no
// namespace grant, which a second update would keep in place of the grants
// it derives.
type accountChange struct {
	// name says which account, as in "user alice".
	name string
	// disable reports an account limited to some namespaces, none of them
	// the default one: v2 shows every account the DAGs without a workspace,
	// so it goes disabled, and a key expires.
	disable bool
	apply   func(context.Context) error
}

func (u *Undo) accountChanges(ctx context.Context, known []namespace.Namespace) ([]accountChange, error) {
	workspaces := make(map[string]string, len(known))
	for _, ns := range known[1:] {
		workspaces[ns.ID] = ns.MigratedFrom
	}
	defaultID := known[0].ID
	// v2Access returns what v2 reads in place of access and grants, and
	// whether the account would see more there.
	v2Access := func(access *auth.WorkspaceAccess, grants []auth.NamespaceGrant) (*auth.WorkspaceAccess, bool) {
		if auth.NormalizeWorkspaceAccess(access).All {
			return access, false
		}
		limited := &auth.WorkspaceAccess{}
		onDefault := false
		for _, grant := range grants {
			if ws, ok := workspaces[grant.NamespaceID]; ok {
				limited.Grants = append(limited.Grants, auth.WorkspaceGrant{Workspace: ws, Role: grant.Role})
			}
			onDefault = onDefault || grant.NamespaceID == defaultID
		}
		return limited, !onDefault
	}

	server := persisfile.NewServerStores(u.cfg)
	var changes []accountChange
	if u.cfg.Paths.UsersDir != "" {
		users, err := server.UserStore()
		if err != nil {
			return nil, fmt.Errorf("open the users: %w", err)
		}
		list, err := users.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the users: %w", err)
		}
		for _, user := range list {
			if len(user.NamespaceGrants) == 0 {
				continue
			}
			access, disable := v2Access(user.WorkspaceAccess, user.NamespaceGrants)
			changes = append(changes, accountChange{
				name: "user " + user.Username, disable: disable && !user.IsDisabled,
				apply: func(ctx context.Context) error {
					user.WorkspaceAccess, user.NamespaceGrants = access, nil
					user.IsDisabled = user.IsDisabled || disable
					return users.Update(ctx, user)
				},
			})
		}
	}
	if u.cfg.Paths.APIKeysDir != "" {
		keys, err := server.APIKeyStore()
		if err != nil {
			return nil, fmt.Errorf("open the API keys: %w", err)
		}
		list, err := keys.List(ctx)
		if err != nil {
			return nil, fmt.Errorf("read the API keys: %w", err)
		}
		now := u.m.now()
		for _, key := range list {
			if len(key.NamespaceGrants) == 0 {
				continue
			}
			access, disable := v2Access(key.WorkspaceAccess, key.NamespaceGrants)
			disable = disable && (key.ExpiresAt == nil || key.ExpiresAt.After(now))
			changes = append(changes, accountChange{
				name: "API key " + key.Name, disable: disable,
				apply: func(ctx context.Context) error {
					key.WorkspaceAccess, key.NamespaceGrants = access, nil
					if disable {
						key.ExpiresAt = &now
					}
					return keys.Update(ctx, key)
				},
			})
		}
	}
	accounts := server.ServiceAccountStore()
	list, err := accounts.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the service accounts: %w", err)
	}
	for _, account := range list {
		if len(account.NamespaceGrants) == 0 {
			continue
		}
		access, disable := v2Access(account.WorkspaceAccess, account.NamespaceGrants)
		changes = append(changes, accountChange{
			name: "service account " + account.Name, disable: disable && !account.Disabled,
			apply: func(ctx context.Context) error {
				account.WorkspaceAccess, account.NamespaceGrants = access, nil
				account.Disabled = account.Disabled || disable
				return accounts.Update(ctx, account)
			},
		})
	}
	return changes, nil
}

// mergeSchedulerState gives v2's one scheduler state the latest tick of
// every known namespace and, for each DAG name, the latest watermark with
// the catch-up slots saved beside it, so v2 runs no slot again that v3 ran
// or skipped. What v2 holds there already takes part. The namespaces' own
// records go aside.
func (u *Undo) mergeSchedulerState(ctx context.Context, known []namespace.Namespace) error {
	v2 := store.NewSchedulerStateStore(persisfile.NewBackend(u.cfg.Paths).Collection(persis.CollectionSchedulerState))
	stores := []*store.SchedulerStateStore{v2}
	for _, ns := range known {
		paths, err := persisfile.NamespaceStorePaths(u.cfg, ns.Name)
		if err != nil {
			return err
		}
		stores = append(stores, schedulerStateStore(paths))
	}
	merged := &schedulerstate.State{DAGs: make(map[string]schedulerstate.DAGWatermark)}
	slots := make(map[string][]time.Time)
	// latest tells, by DAG name, when the watermark that merged holds came
	// due, and whether its store saved slots of the DAG.
	latest := make(map[string]time.Time)
	for _, s := range stores {
		state, err := s.Load(ctx)
		if err != nil {
			return err
		}
		saved, err := s.LoadCatchup(ctx)
		if err != nil {
			return err
		}
		if state.LastTick.After(merged.LastTick) {
			merged.LastTick = state.LastTick
		}
		for name, wm := range state.DAGs {
			at := wm.LastScheduledTime
			if wm.LastSlot != nil && wm.LastSlot.At.After(at) {
				at = wm.LastSlot.At
			}
			if have, ok := latest[name]; ok && !at.After(have) {
				continue
			}
			latest[name], merged.DAGs[name] = at, wm
			delete(slots, name)
			if saved[name] != nil {
				slots[name] = saved[name]
			}
		}
		for name, at := range saved {
			if _, ok := latest[name]; !ok && slots[name] == nil {
				slots[name] = at
			}
		}
	}
	if merged.LastTick.IsZero() && len(merged.DAGs) == 0 && len(slots) == 0 {
		return nil
	}
	if err := u.held(); err != nil {
		return err
	}
	if err := v2.Save(ctx, merged); err != nil {
		return err
	}
	if len(slots) == 0 {
		return nil
	}
	return v2.SaveCatchup(ctx, slots)
}

// v2QueueItem is a queued item as v2 writes it.
type v2QueueItem struct {
	FileName  string          `json:"fileName"`
	DAGRun    ir.DAGRunRef    `json:"dagRun"`
	QueuedAt  time.Time       `json:"queuedAt"`
	Admission json.RawMessage `json:"admission,omitempty"`
}

// returnQueuedRuns puts each run of a known namespace that still waits in a
// server-wide queue back in v2's queue of the same name, under the ID that
// v2 gave it. A run that v3 started left the queue already. The index of a
// queue that gets an item goes, so v2 reads the queue from its items.
func (u *Undo) returnQueuedRuns(ctx context.Context, known []namespace.Namespace) error {
	server := persisfile.NewCollection(persisfile.SharedQueueDir(u.cfg.Paths))
	v2 := persisfile.NewBackend(u.cfg.Paths).Collection(persis.CollectionQueue)
	records, err := listRecords(ctx, server)
	if err != nil {
		return err
	}
	for _, rec := range records {
		queue, id, _ := strings.Cut(rec.ID, "/")
		var item struct {
			v2QueueItem
			Namespace string `json:"namespace"`
			Origin    string `json:"origin"`
		}
		if !strings.HasPrefix(id, "item_") || persis.Decode(rec, &item) != nil ||
			!slices.ContainsFunc(known, func(ns namespace.Namespace) bool {
				return item.Namespace == ns.ID || (item.Namespace == "" && ns.MigratedFrom == "")
			}) {
			continue
		}
		if _, origin, ok := strings.Cut(item.Origin, "/"); ok {
			id = origin
		}
		item.FileName = id + ".json"
		data, err := persis.Encode(item.v2QueueItem)
		if err != nil {
			return err
		}
		if err := u.held(); err != nil {
			return err
		}
		err = v2.Create(ctx, &persis.Record{ID: queue + "/" + id, Data: data, CreatedAt: rec.CreatedAt, UpdatedAt: rec.UpdatedAt})
		if err != nil && !errors.Is(err, persis.ErrConflict) {
			return err
		}
		for _, drop := range []struct {
			col persis.Collection
			id  string
		}{{v2, queue + "/.queue-index"}, {server, rec.ID}} {
			if err := u.held(); err != nil {
				return err
			}
			if err := drop.col.Delete(ctx, drop.id); err != nil && !errors.Is(err, persis.ErrNotFound) {
				return err
			}
		}
	}
	return nil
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
	var procDirs []string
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
// was made before since and changed after it.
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
		if s.Secret.CreatedAt.Before(since) && (s.Secret.UpdatedAt.After(since) || rotated) {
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
