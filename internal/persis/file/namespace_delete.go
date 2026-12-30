// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package file

import (
	"context"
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
	"github.com/dagucloud/dagu/v3/internal/browserhost"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	filedagrun "github.com/dagucloud/dagu/v3/internal/persis/file/dagrun"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespacerecord"
	fileserviceregistry "github.com/dagucloud/dagu/v3/internal/persis/file/serviceregistry"
	"github.com/dagucloud/dagu/v3/internal/serviceregistry"
)

var (
	// releaseTimeout bounds the wait for live processes to release a
	// namespace. It outlasts the time a process that died stays in the
	// service registry, and stays under the server's HTTP write timeout.
	releaseTimeout = 45 * time.Second
	// releasePollInterval is how often the service registry is read while
	// a delete waits.
	releasePollInterval = time.Second
)

// unmarkTimeout bounds the removal of the mark of a refused delete, which
// goes on after the caller gives up.
const unmarkTimeout = 10 * time.Second

// releasingServices are the services whose processes open namespace stores
// and record the namespaces they release.
var releasingServices = []serviceregistry.ServiceName{
	serviceregistry.ServiceNameServer,
	serviceregistry.ServiceNameScheduler,
	serviceregistry.ServiceNameCoordinator,
}

// runsAhead is how far past now the run check looks, so that a run that a
// host whose clock is ahead of this one filed under the next day is seen.
const runsAhead = 24 * time.Hour

// runsUntil returns the end of the runs the run check reads.
func runsUntil() persis.TimeInUTC {
	return persis.NewUTC(time.Now().Add(runsAhead))
}

// unfinishedStatuses are the statuses of a run that is not finished.
var unfinishedStatuses = []ir.Status{ir.Queued, ir.Running, ir.Waiting}

// DeleteNamespaceOptions holds what DeleteNamespace reads besides the server's
// stores.
type DeleteNamespaceOptions struct {
	// Wiki is the part of the default wiki that migrated namespaces use. Nil
	// means no namespace uses any.
	Wiki NamespaceWiki
	// Users and APIKeys hold the grants on namespaces. Nil opens the server's.
	Users   auth.UserStore
	APIKeys auth.APIKeyStore
	// GrantsLock, when set, is held while the grants, service accounts, and
	// API keys change, so that other writes do not overwrite them.
	GrantsLock sync.Locker
	// ServiceAccountDeleted, when set, is called with each service account
	// the delete deletes, also when the delete then fails. It runs while
	// GrantsLock is held.
	ServiceAccountDeleted func(account auth.ServiceAccount)
	// DeleteSignIns, when set, deletes the sign-ins of agent CLIs that p
	// keeps on this host. It succeeds when p has none.
	DeleteSignIns func(ctx context.Context, p namespace.Namespace) error
}

// NamespaceWiki is the part of the default wiki directory and its stores
// that namespaces made by migration use.
type NamespaceWiki interface {
	// InPlacePages reports whether the wiki folder that p, a migrated
	// namespace, reads in place holds pages.
	InPlacePages(ctx context.Context, p namespace.Namespace) (bool, error)
	// SettleHistory leaves no attachment, revision, or page metadata of p's
	// pages in the default wiki's stores, so that removing p's directories
	// removes them all. p is released.
	SettleHistory(ctx context.Context, p namespace.Namespace) error
}

// DeleteNamespace deletes the namespace called name, matched without regard to
// case, and returns it as it was. It marks the namespace deleting and waits
// until every live server, scheduler, and coordinator has released it. It
// then removes the namespace's DAG directory, its state directories, its
// grants, each service account left with no role with its keys, each API
// key left with no role, and last its registry entry, which holds its Dagu
// Cloud binding. One create or delete of a namespace runs at a time, across
// every process that shares paths.data_dir.
//
// It returns an error wrapping namespace.ErrNotFound when no namespace has the
// name, namespace.ErrDefaultNamespace for the default namespace,
// namespace.ErrLifecycleBusy while another create or delete runs, and
// namespace.ErrDeleteRefused while the namespace has a run that is not
// finished, a git checkout tracks files in its DAG directory, its DAG
// directory or a state directory holds a protected path, the registry records a file that runs
// in place as the namespace's, its in-place wiki folder holds pages, it owns
// connections, a browser session of this host keeps its browser open on a
// profile that the delete would remove, or a live process does not release
// it in time. A refused delete changes nothing, and removes the mark it set.
// A delete that fails while removing keeps the mark, and a later delete of
// the namespace finishes it.
func DeleteNamespace(
	ctx context.Context,
	cfg *config.Config,
	server *ServerStores,
	registry namespace.Registry,
	name string,
	opts DeleteNamespaceOptions,
) (namespace.Namespace, error) {
	if strings.EqualFold(name, namespace.DefaultName) {
		return namespace.Namespace{}, namespace.ErrDefaultNamespace
	}
	var p namespace.Namespace
	err := withLifecycleLock(ctx, cfg, func(held func() error) error {
		var err error
		p, err = deleteNamespace(ctx, cfg, server, registry, name, opts, held)
		return err
	})
	return p, err
}

// deleteNamespace is DeleteNamespace under the lifecycle lock, so no other
// delete marks or unmarks the namespace meanwhile. held reports that this
// process holds the lock still.
func deleteNamespace(
	ctx context.Context,
	cfg *config.Config,
	server *ServerStores,
	registry namespace.Registry,
	name string,
	opts DeleteNamespaceOptions,
	held func() error,
) (namespace.Namespace, error) {
	p, err := registry.Get(ctx, name)
	if err != nil {
		return namespace.Namespace{}, err
	}
	paths, err := cfg.NamespacePaths(p.Name)
	if err != nil {
		return p, err
	}
	// An earlier delete that failed while removing left its mark, which
	// stays whatever this one finds. A mark left by one that ended before
	// it removed anything goes as a new one's does.
	resumed, err := removalStarted(cfg, p.ID)
	if err != nil {
		return p, err
	}
	// unmark removes the mark of a refused delete, also when the caller
	// gave up, or it would keep the namespace unavailable.
	unmark := func(cause error) error {
		if heldErr := held(); heldErr != nil {
			return errors.Join(cause, heldErr)
		}
		unmarkCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unmarkTimeout)
		defer cancel()
		if _, err := registry.SetDeleting(unmarkCtx, p.ID, false); err != nil {
			// The namespace stays marked, so the delete did change it.
			return fmt.Errorf("%v; the namespace stays marked deleting: %w", cause, err)
		}
		return cause
	}
	// A delete bound to be refused never sets the mark.
	if err := checkDeletable(ctx, cfg, server, paths, p, opts); err != nil {
		if p.Deleting && !resumed {
			return p, unmark(err)
		}
		return p, err
	}
	if p, err = registry.SetDeleting(ctx, p.ID, true); err != nil {
		return p, err
	}
	err = waitReleased(ctx, cfg.Paths.ServiceRegistryDir, p.DeleteMark)
	if err == nil {
		err = refuseUnfinishedRuns(ctx, cfg, server, p)
	}
	if err == nil {
		// Files may have changed during the wait.
		err = checkDeletable(ctx, cfg, server, paths, p, opts)
	}
	if err == nil {
		err = held()
	}
	if err != nil {
		// A lock taken over leaves the mark to the delete that took it.
		if !resumed && !errors.Is(err, namespace.ErrLifecycleBusy) {
			return p, unmark(err)
		}
		return p, err
	}
	if err := startRemoval(cfg, p.ID); err != nil {
		return p, err
	}
	if err := removeNamespace(ctx, server, registry, paths, p, opts, held); err != nil {
		return p, err
	}
	return p, endRemoval(cfg, p.ID)
}

// removalDirName is the directory in paths.data_dir that holds a file for
// each namespace whose removal started, so that a delete that ended before
// it can tell its mark from one whose removal must be finished.
const removalDirName = "namespaces-removing"

// startRemoval records that the removal of the namespace with the given ID
// started.
func startRemoval(cfg *config.Config, id string) error {
	dir := filepath.Join(cfg.Paths.DataDir, removalDirName)
	if err := fileutil.MkdirAll(dir, namespaceDirPermission); err != nil {
		return fmt.Errorf("record the removal of namespace %s: %w", id, err)
	}
	if err := fileutil.WriteFileAtomic(filepath.Join(dir, id), nil, 0o600); err != nil {
		return fmt.Errorf("record the removal of namespace %s: %w", id, err)
	}
	return nil
}

// removalStarted reports whether the removal of the namespace with the given
// ID started.
func removalStarted(cfg *config.Config, id string) (bool, error) {
	_, err := os.Stat(filepath.Join(cfg.Paths.DataDir, removalDirName, id))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// endRemoval drops the record that the removal of the namespace with the
// given ID started, once it ended.
func endRemoval(cfg *config.Config, id string) error {
	if err := fileutil.Remove(filepath.Join(cfg.Paths.DataDir, removalDirName, id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("drop the removal record of namespace %s: %w", id, err)
	}
	return nil
}

// checkDeletable refuses a delete for what the namespace's files and the
// registry tell, before anything changes.
func checkDeletable(
	ctx context.Context,
	cfg *config.Config,
	server *ServerStores,
	paths config.NamespacePaths,
	p namespace.Namespace,
	opts DeleteNamespaceOptions,
) error {
	// The state directories are removed too, with the state that links in
	// them lead to, so none may hold a protected path either.
	linked, err := linkedState(cfg, paths, p)
	if err != nil {
		return err
	}
	removed := slices.Concat([]string{paths.DAGsDir}, paths.RecordDirs, linked)
	for _, dir := range removed {
		if err := cfg.CheckNamespaceDAGsDir(dir); err != nil {
			return fmt.Errorf("%w: %w", namespace.ErrDeleteRefused, err)
		}
	}
	if err := refuseBrowserSessions(cfg, removed); err != nil {
		return err
	}
	checkout, err := trackingCheckout(paths.DAGsDir)
	if err != nil {
		return err
	}
	if checkout != "" {
		return fmt.Errorf("%w: the git repository %s tracks files in its DAG directory; remove them there first",
			namespace.ErrDeleteRefused, checkout)
	}
	files, err := server.inPlace.InPlaceFiles(ctx, p.Name)
	if err != nil {
		return err
	}
	if len(files) > 0 {
		// The record ends only once the DAG directory has a DAG of the
		// same name; removing the file leaves it.
		return fmt.Errorf("%w: the registry records %s as a file that runs in place as its own; move it into %s first",
			namespace.ErrDeleteRefused, files[0], paths.DAGsDir)
	}
	// Removing a connection revokes its tokens; removing the namespace's
	// directories would not.
	conns, err := namespaceConnectionNames(paths)
	if err != nil {
		return err
	}
	if len(conns) > 0 {
		return fmt.Errorf("%w: it owns the connections %s; remove them first",
			namespace.ErrDeleteRefused, strings.Join(conns, ", "))
	}
	if p.MigratedFrom != "" && opts.Wiki != nil {
		holds, err := opts.Wiki.InPlacePages(ctx, p)
		if err != nil {
			return err
		}
		if holds {
			return fmt.Errorf("%w: the wiki folder %s it reads in place holds pages; move them to its wiki/ or remove them first",
				namespace.ErrDeleteRefused, p.MigratedFrom)
		}
	}
	return nil
}

// refuseBrowserSessions refuses the delete while a browser session of this
// host keeps its browser open on a profile in one of dirs, also when a link
// spells either another way.
func refuseBrowserSessions(cfg *config.Config, dirs []string) error {
	sessions, err := browserhost.NewInteractiveStore(filepath.Join(cfg.Paths.DataDir, browserhost.DataDirName)).List()
	if err != nil {
		return fmt.Errorf("read the browser sessions: %w", err)
	}
	var removed []os.FileInfo
	for _, dir := range dirs {
		if info, err := os.Stat(dir); err == nil {
			removed = append(removed, info)
		}
	}
	for _, session := range sessions {
		if session.HoldsProfile() && inDirs(session.UserDataDir, removed) {
			return fmt.Errorf("%w: browser profile %q is held by browser session %s; close it with \"dagu browser session close %s\"",
				namespace.ErrDeleteRefused, session.Profile, session.ID, session.ID)
		}
	}
	return nil
}

// inDirs reports whether path is one of dirs or lies in one.
func inDirs(path string, dirs []os.FileInfo) bool {
	for {
		info, err := os.Stat(path)
		if err == nil && slices.ContainsFunc(dirs, func(dir os.FileInfo) bool { return os.SameFile(info, dir) }) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

// refuseUnfinishedRuns refuses the delete while p, which every live process
// has released, or its library has a run that is not finished. No run of p
// starts once every process has released it. It opens only the stores that
// record runs, which create no DAG directory.
func refuseUnfinishedRuns(ctx context.Context, cfg *config.Config, server *ServerStores, p namespace.Namespace) error {
	// A dispatched run may record no status a worker has not started.
	dispatched, err := server.DispatchTaskStore.NamespaceTask(ctx, p.ID)
	if err != nil {
		return fmt.Errorf("read the dispatched runs: %w", err)
	}
	if dispatched != nil {
		return refuseRun(ir.DAGRunRef{Name: dispatched.Target, ID: dispatched.DAGRunID}, "dispatched to a worker")
	}
	// A worker that took a run holds its lease before it records a status.
	leases, err := server.DAGRunLeaseStore.ListAll(ctx)
	if err != nil {
		return fmt.Errorf("read the worker leases: %w", err)
	}
	for _, lease := range leases {
		if lease.Namespace.ID == p.ID {
			return refuseRun(lease.DAGRun, "held by worker "+lease.WorkerID)
		}
	}
	settings, err := NewNamespaceSettings(cfg, server, p.Name)
	if err != nil {
		return err
	}
	runs := &NamespaceStores{NamespaceSettings: settings}
	runs.openRuns(cfg, settings.Paths, settings.backend, runPaths(cfg, settings.Paths, p.MigratedFrom != ""),
		filepath.Join(settings.Paths.OtherStateDir, ephemeralRunsDirName), NamespaceStoreOptions{})
	// Its runs that wait in a queue every namespace shares count too.
	runs.shareQueues(cfg, server, p)
	if err := runs.openLibrary(cfg, p.Name, NamespaceStoreOptions{}); err != nil {
		return err
	}
	for _, s := range []*NamespaceStores{runs, runs.library} {
		if err := refuseUnfinishedRun(ctx, s); err != nil {
			return err
		}
		// The repository lists no ephemeral run, which may wait for an
		// approval with no process left.
		ephemeral := filedagrun.NewStore(filepath.Join(s.Paths.OtherStateDir, ephemeralRunsDirName))
		page, err := ephemeral.QueryStatuses(ctx, persis.DAGRunStatusQuery{
			Statuses: unfinishedStatuses, To: runsUntil(), Limit: 1,
		})
		if err != nil {
			return fmt.Errorf("read the ephemeral runs: %w", err)
		}
		if len(page.Items) > 0 {
			status := page.Items[0]
			return refuseRun(status.DAGRun(), status.Status.String())
		}
	}
	return nil
}

// waitReleased waits until every live process of the services that open
// namespace stores has recorded the release of the namespace marked with mark,
// by the service registry in dir.
func waitReleased(ctx context.Context, dir string, mark string) error {
	deadline := time.Now().Add(releaseTimeout)
	for {
		// A registry of its own on each read keeps out the members that an
		// earlier read cached, which may predate the mark.
		holders, err := namespaceHolders(ctx, fileserviceregistry.New(dir), mark)
		if err != nil {
			return err
		}
		if len(holders) == 0 {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: %s did not release it; try again", namespace.ErrDeleteRefused, strings.Join(holders, ", "))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(releasePollInterval):
		}
	}
}

// namespaceHolders names the live processes that have not recorded the
// release of the namespace marked with mark.
func namespaceHolders(ctx context.Context, registry serviceregistry.ServiceRegistry, mark string) ([]string, error) {
	var holders []string
	for _, service := range releasingServices {
		members, err := registry.GetServiceMembers(ctx, service)
		if err != nil {
			return nil, fmt.Errorf("read the %s members of the service registry: %w", service, err)
		}
		for _, member := range members {
			if !slices.Contains(member.ReleasedNamespaces, mark) {
				holders = append(holders, fmt.Sprintf("%s %s", service, member.ID))
			}
		}
	}
	return holders, nil
}

// refuseUnfinishedRun refuses the delete while s records a run that is
// queued, running, or waiting.
func refuseUnfinishedRun(ctx context.Context, s *NamespaceStores) error {
	items, err := s.QueueStore.All(ctx)
	if err != nil {
		return fmt.Errorf("read the queues: %w", err)
	}
	if len(items) > 0 {
		ref, err := items[0].Data()
		if err != nil {
			return fmt.Errorf("read a queued run: %w", err)
		}
		return refuseRun(*ref, "queued")
	}
	alive, err := s.ProcRepository.ListAllAlive(ctx)
	if err != nil {
		return fmt.Errorf("read the running processes: %w", err)
	}
	for _, refs := range alive {
		if len(refs) > 0 {
			return refuseRun(refs[0], "running")
		}
	}
	page, err := s.DAGRunRepository.ListStatusesPage(ctx, persis.DAGRunListOptions{
		Statuses:   unfinishedStatuses,
		AllHistory: true,
		To:         runsUntil(),
		Limit:      1,
	})
	if err != nil {
		return fmt.Errorf("read the runs: %w", err)
	}
	if len(page.Items) > 0 {
		status := page.Items[0]
		return refuseRun(status.DAGRun(), status.Status.String())
	}
	return nil
}

// refuseRun refuses the delete for the run ref, which is in state.
func refuseRun(ref ir.DAGRunRef, state string) error {
	return fmt.Errorf("%w: run %s of DAG %s is %s", namespace.ErrDeleteRefused, ref.ID, ref.Name, state)
}

// removeNamespace removes p, which every live process has released, in the
// order a later delete can resume from: its files first, its registry
// entry last. Each step starts only while held reports the lifecycle lock
// held, so that a delete that stalled while another finished does not
// remove a namespace made since under the same name.
func removeNamespace(
	ctx context.Context,
	server *ServerStores,
	registry namespace.Registry,
	paths config.NamespacePaths,
	p namespace.Namespace,
	opts DeleteNamespaceOptions,
	held func() error,
) error {
	if p.MigratedFrom != "" && opts.Wiki != nil {
		if err := opts.Wiki.SettleHistory(ctx, p); err != nil {
			return fmt.Errorf("move the wiki history of namespace %s: %w", p.Name, err)
		}
	}
	if err := held(); err != nil {
		return err
	}
	if err := fileutil.RemoveAll(paths.DAGsDir); err != nil {
		return fmt.Errorf("remove the DAG directory %s: %w", paths.DAGsDir, err)
	}
	if err := held(); err != nil {
		return err
	}
	// The links lie in the state directories, so what they lead to goes
	// first.
	if err := removeLinkedState(server.cfg, paths, p); err != nil {
		return err
	}
	for _, dir := range paths.RecordDirs {
		if err := held(); err != nil {
			return err
		}
		if err := removeStateDir(dir, p); err != nil {
			return err
		}
	}
	if err := held(); err != nil {
		return err
	}
	if opts.DeleteSignIns != nil {
		if err := opts.DeleteSignIns(ctx, p); err != nil {
			return fmt.Errorf("delete the sign-ins of namespace %s: %w", p.Name, err)
		}
	}
	if err := removeGrants(ctx, server, p.ID, opts); err != nil {
		return err
	}
	return registry.Delete(ctx, p.ID)
}

// removeStateDir removes dir, a state directory of p, unless it records
// another namespace. A dir that records none, as one that a delete stopped
// part way through left, is removed too: the registry entry, which keeps
// the name from a new namespace, goes only after it.
func removeStateDir(dir string, p namespace.Namespace) error {
	record, err := namespacerecord.Read(dir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil && record.ID != p.ID {
		return nil
	}
	if err := fileutil.RemoveAll(dir); err != nil {
		return fmt.Errorf("remove the state directory %s: %w", dir, err)
	}
	return nil
}

// setApartDirName is the folder of a state root that holds the state of
// each namespace apart, under the namespace's name.
const setApartDirName = "namespaces"

// linkedState returns the state that the links migration made for p, a
// migrated namespace, lead to, as migrationLinks finds it.
func linkedState(cfg *config.Config, paths config.NamespacePaths, p namespace.Namespace) ([]string, error) {
	if p.MigratedFrom == "" {
		return nil, nil
	}
	return migrationLinks(cfg, paths, p)
}

// migrationLinks returns the state that the links migration made for p
// lead to: each of p's state roots that is a link to where
// migratedStateTarget places it for the default namespace's same root, on
// another file system, and that records no other namespace. A link that
// leads anywhere else is not followed. A folder whose record cannot be
// read refuses the delete.
func migrationLinks(cfg *config.Config, paths config.NamespacePaths, p namespace.Namespace) ([]string, error) {
	defaults, err := cfg.NamespacePaths(namespace.DefaultName)
	if err != nil {
		return nil, err
	}
	var targets []string
	for _, root := range DAGStateRoots(defaults, paths) {
		info, err := os.Lstat(root.To)
		if err != nil || info.Mode()&fs.ModeSymlink == 0 {
			continue
		}
		target, err := filepath.EvalSymlinks(root.To)
		if err != nil {
			// A link that leads nowhere holds nothing.
			continue
		}
		from, err := filepath.EvalSymlinks(root.From)
		if err != nil || target != migratedStateTarget(from, p.Name) {
			continue
		}
		// A folder that records a namespace must record p.
		record, err := namespacerecord.Read(target)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return nil, fmt.Errorf("%w: the state %s that %s leads to has a record that cannot be read: %w",
				namespace.ErrDeleteRefused, target, root.To, err)
		case record.ID != p.ID:
			continue
		}
		targets = append(targets, target)
	}
	return targets, nil
}

// migratedStateTarget returns where migration keeps the state of the
// namespace called name that moves from the default namespace's root, whose
// real directory is from: namespaces/<name> in it, or beside it when it is
// itself namespaces/default. It follows the rule of linkStateRoots in the
// migration package.
func migratedStateTarget(from, name string) string {
	if filepath.Base(from) == namespace.DefaultName && filepath.Base(filepath.Dir(from)) == setApartDirName {
		return filepath.Join(filepath.Dir(from), name)
	}
	return filepath.Join(from, setApartDirName, name)
}

// removeLinkedState removes the state that migration links of p lead to,
// as linkedState finds it.
func removeLinkedState(cfg *config.Config, paths config.NamespacePaths, p namespace.Namespace) error {
	targets, err := linkedState(cfg, paths, p)
	if err != nil {
		return err
	}
	for _, target := range targets {
		if err := fileutil.RemoveAll(target); err != nil {
			return fmt.Errorf("remove the state %s that a link of namespace %s leads to: %w", target, p.Name, err)
		}
	}
	return nil
}

// removeGrants removes every grant on the namespace with the given ID, each
// service account that has no role without its grant together with its
// keys, and each API key that has no role without its grant.
func removeGrants(ctx context.Context, server *ServerStores, id string, opts DeleteNamespaceOptions) error {
	users, keys := opts.Users, opts.APIKeys
	var err error
	if users == nil {
		if users, err = server.UserStore(); err != nil {
			return err
		}
	}
	if keys == nil {
		if keys, err = server.APIKeyStore(); err != nil {
			return err
		}
	}
	if opts.GrantsLock != nil {
		opts.GrantsLock.Lock()
		defer opts.GrantsLock.Unlock()
	}
	if err := users.RemoveNamespaceGrants(ctx, id); err != nil {
		return fmt.Errorf("remove the user grants: %w", err)
	}
	accounts := server.ServiceAccountStore()
	deleted, err := accounts.RemoveNamespaceGrants(ctx, id, accountKeysDeleter(keys))
	if opts.ServiceAccountDeleted != nil {
		for _, account := range deleted {
			opts.ServiceAccountDeleted(account)
		}
	}
	if err != nil {
		return fmt.Errorf("remove the service account grants: %w", err)
	}
	// An account that survives keeps its keys, whatever their copies hold.
	survivors, err := accounts.List(ctx)
	if err != nil {
		return fmt.Errorf("read the service accounts: %w", err)
	}
	surviving := make(map[string]bool, len(survivors))
	for _, account := range survivors {
		surviving[account.ID] = true
	}
	hasAccount := func(accountID string) bool { return surviving[accountID] }
	if err := keys.RemoveNamespaceGrants(ctx, id, hasAccount); err != nil {
		return fmt.Errorf("remove the API key grants: %w", err)
	}
	return nil
}

// accountKeysDeleter returns what deletes every key of a service account.
// It reads the keys on each call, which runs under the lock that holds back
// a key create on that account, so a key created on an account after an
// earlier account was deleted is not missed.
func accountKeysDeleter(keys auth.APIKeyStore) func(ctx context.Context, accountID string) error {
	return func(ctx context.Context, accountID string) error {
		list, err := keys.List(ctx)
		if err != nil {
			return fmt.Errorf("read the API keys: %w", err)
		}
		for _, key := range list {
			if key.ServiceAccountID != accountID {
				continue
			}
			if err := keys.Delete(ctx, key.ID); err != nil && !errors.Is(err, auth.ErrAPIKeyNotFound) {
				return fmt.Errorf("delete API key %s: %w", key.Name, err)
			}
		}
		return nil
	}
}
