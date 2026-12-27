// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gofrs/flock"
	"github.com/google/uuid"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// The folder of the sandboxes of a host, Host.Dir:
//
//	clis/                       the builds of agent CLIs of package clicache
//	images/                     the image store of package image
//	named/<namespace>/<name>/   a named sandbox, where <namespace> is
//	                            "default" for the default namespace, and
//	                            the ID of any other
//	programs/                   copies of the programs that run sandboxes
//	                            on Linux, of package platform, which owners
//	                            run, and no upgrade replaces
//	    copy.lock               held while a copy is checked or made, and
//	                            while the copies that no owner runs are
//	                            removed
//	    <release>/              the programs of a release of dagu
//	        use.lock            held shared by each owner that runs them
//	runs.lock                   held while the folder of a run is made, and
//	                            while the folders of ended runs are swept
//	runs/<run>/                 the sandboxes of a DAG run
//	    run.lock                held shared by the process of the run
//	    <settings>/             a sandbox of the run
//	sign-ins/<namespace>/       the sign-ins of a namespace, named as in named/
//	    <cli>/                  the credential with which a person signed
//	                            the agent CLI cli in for the steps of the
//	                            namespace, and its locks
//	    <cli>.pending/<id>/     what the CLI writes while a person signs it
//	                            in, until Dagu moves the credential to <cli>/
//	running.lock                held while running/ and waiting/ change
//	running/<key>               the share of a sandbox among the limits of
//	                            the host, held by its owner
//	waiting/<turn>              held by an owner that waits for a share
//	disk.lock                   held while Dagu deletes a named sandbox, an
//	                            image, a build of an agent CLI, a sign-in,
//	                            or what trash/ holds, and from the check of
//	                            the image of a new sandbox until its record
//	                            names that image
//	trash/<name>/               a named sandbox or a sign-in that is being
//	                            deleted
//	shared/, shared.lock        the list of sandbox.Folders
//	id                          the ID of this folder, which Host.ID makes
//	host-settings.json          the settings of the host that a person
//	                            set, which Host.SetSettings writes
//
// The folder of a sandbox:
//
//	owner.lock     held by its owner while it lives
//	start.lock     held by the process that starts an owner, and by the
//	               one that moves the folder to trash/
//	owner.sock     where the owner takes connections
//	owner.log      what the owner and runsc print
//	state.json     whether the sandbox runs, stops, or is stopped, and
//	               the steps that use it, while its owner lives
//	settings.json  the image of its files, and the settings of its last
//	               start
//	unsaved        why the kept files may lack changes of steps, until a
//	               save keeps them all
//	used           its modification time is the last use of the sandbox
//	size           the size of the sandbox in bytes, as measured last
//	excluded       the folders of the host that hold excluded folders of
//	               commands, for which the sandbox may keep folders of its
//	               own, each followed by a NUL byte
//	sandbox/       the files of the sandbox, which its kind keeps
const (
	clisDir       = "clis"
	imagesDir     = "images"
	namedDir      = "named"
	programsDir   = "programs"
	runsDir       = "runs"
	signInsDir    = "sign-ins"
	runsLockFile  = "runs.lock"
	trashDir      = "trash"
	runLockFile   = "run.lock"
	ownerLockFile = "owner.lock"
	startLockFile = "start.lock"
	socketFile    = "owner.sock"
	logFile       = "owner.log"
	stateFile     = "state.json"
	settingsFile  = "settings.json"
	unsavedFile   = "unsaved"
	usedFile      = "used"
	sizeFile      = "size"
	excludedFile  = "excluded"
	sandboxDir    = "sandbox"

	runningLockFile  = "running.lock"
	runningDir       = "running"
	waitingDir       = "waiting"
	diskLockFile     = "disk.lock"
	idFile           = "id"
	hostSettingsFile = "host-settings.json"

	dirMode  = 0o700
	fileMode = 0o600
)

// Named returns the folder of the sandbox name of the namespace ns.
func (h Host) Named(ns Namespace, name string) (Box, error) {
	folder, err := ns.folder()
	if err != nil {
		return Box{}, err
	}
	if err := sandbox.CheckName(name); err != nil {
		return Box{}, fmt.Errorf("the sandbox name %q: %w", name, err)
	}
	return Box{Dir: filepath.Join(h.Dir, namedDir, folder, name)}, nil
}

// folder returns the folder in named/ of the named sandboxes of ns. It
// refuses a namespace other than the default one without an ID, whose
// sandboxes would be those of the default namespace, and an ID that is not
// a UUID, which may lead to another folder, as "." leads to named/.
func (ns Namespace) folder() (string, error) {
	switch {
	case ns.ID == "" && ns.Name == namespace.DefaultName:
		return namespace.DefaultName, nil
	case ns.ID == "":
		return "", fmt.Errorf("the namespace %q has no ID", ns.Name)
	case !isNamespaceID(ns.ID):
		return "", fmt.Errorf("the ID %q of the namespace %q is not a UUID", ns.ID, ns.Name)
	}
	return ns.ID, nil
}

// holds reports whether dir is the folder of a named sandbox of ns on the
// host whose folder is host. A namespace that folder refuses has none.
func (ns Namespace) holds(host, dir string) bool {
	folder, err := ns.folder()
	return err == nil && filepath.Dir(dir) == filepath.Join(host, namedDir, folder)
}

// folderID returns the ID of the namespace whose named sandboxes the folder
// of named/ called folder holds, as Namespace.ID has it, and false when the
// folder holds those of no namespace.
func folderID(folder string) (string, bool) {
	switch {
	case folder == namespace.DefaultName:
		return "", true
	case isNamespaceID(folder):
		return folder, true
	}
	return "", false
}

// isNamespaceID reports whether id is a UUID as the registry of namespaces
// writes one, in lowercase, so that each ID has one folder also where the
// file system ignores case.
func isNamespaceID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

// runPath returns the folder of the sandboxes of a DAG run.
func runPath(host Host, ns Namespace, run ir.DAGRunRef, attempt string) string {
	return filepath.Join(host.Dir, runsDir, sandbox.Key(ns.Name, run.Name, run.ID, attempt))
}

// RunBox returns the folder of the sandbox sb of the DAG run run of ns, and
// the path of the lock of the run. It makes the folder of the run, and holds
// the lock shared until EndRun, or until this process ends. The first time,
// it removes what the runs that ended left behind, and tells log what it
// could not remove.
func (h Host) RunBox(ctx context.Context, ns Namespace, run ir.DAGRunRef, attempt string, sb ir.Sandbox, log io.Writer) (Box, string, error) {
	dir := runPath(h, ns, run, attempt)
	if err := holdRun(ctx, h, dir, log); err != nil {
		return Box{}, "", err
	}
	return Box{Dir: filepath.Join(dir, sandbox.Key(sb))}, filepath.Join(dir, runLockFile), nil
}

// EndRun deletes the sandboxes of a DAG run, and waits until they are gone.
// The process that ends the run calls it.
func EndRun(ctx context.Context, host Host, ns Namespace, run ir.DAGRunRef, attempt string) error {
	dir := runPath(host, ns, run, attempt)
	if err := releaseRun(dir); err != nil {
		return err
	}
	// The owner of a sandbox of the run removes it once the run released
	// its lock; one that does not run leaves it here.
	return removeRun(dir, func(box string) (func(), error) {
		return sandbox.LockWait(ctx, ownerLock(box))
	})
}

// AwaitRunEnd waits until the DAG run whose lock is runLock, as RunBox
// returns it, ended, and returns its lock, so that nothing else removes the
// folder of the run until the owner of a sandbox of the run ended. The
// caller keeps the lock until then: the collector would close its file,
// which releases the lock. When the folder of the run is gone, AwaitRunEnd
// returns at once, with no lock.
func AwaitRunEnd(runLock string) (*flock.Flock, error) {
	lock := flock.New(runLock, flock.SetFlag(os.O_RDWR))
	if err := lock.Lock(); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return lock, nil
}

// runLocks are the runs whose lock this process holds shared, by folder.
var runLocks = struct {
	sync.Mutex
	held map[string]*flock.Flock
}{held: map[string]*flock.Flock{}}

// holdRun makes the folder of a run, and holds its lock shared until
// releaseRun, or until this process ends. The first time, it removes what
// the runs that ended left behind, and tells log what it could not remove.
func holdRun(ctx context.Context, host Host, dir string, log io.Writer) error {
	runLocks.Lock()
	defer runLocks.Unlock()
	if _, ok := runLocks.held[dir]; ok {
		return nil
	}
	if err := os.MkdirAll(host.Dir, dirMode); err != nil {
		return err
	}
	unlock, err := sandbox.LockWait(ctx, sandbox.NewLock(filepath.Join(host.Dir, runsLockFile)))
	if err != nil {
		return err
	}
	defer unlock()
	if err := sweepRuns(filepath.Join(host.Dir, runsDir)); err != nil {
		_, _ = fmt.Fprintf(log, "Dagu could not remove the sandboxes of runs that ended: %s\n", strings.ReplaceAll(err.Error(), "\n", "; "))
	}
	if err := os.MkdirAll(dir, dirMode); err != nil {
		return err
	}
	lock := sandbox.NewLock(filepath.Join(dir, runLockFile))
	if err := lock.RLock(); err != nil {
		return err
	}
	runLocks.held[dir] = lock
	return nil
}

// releaseRun releases the lock of the run in dir, if this process holds it.
func releaseRun(dir string) error {
	runLocks.Lock()
	defer runLocks.Unlock()
	lock, ok := runLocks.held[dir]
	if !ok {
		return nil
	}
	delete(runLocks.held, dir)
	return lock.Unlock()
}

// sweepRuns removes the sandboxes of each run in dir that no process holds,
// and that no owner runs. An owner whose run ended removes its own.
func sweepRuns(dir string) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if e.IsDir() {
			errs = append(errs, sweepRun(filepath.Join(dir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// sweepRun removes the run in dir unless a process holds its lock. Only
// holdRun makes the lock of a run, under runs.lock, so a run without it is
// removed already, or in part.
func sweepRun(dir string) error {
	lock := flock.New(filepath.Join(dir, runLockFile), flock.SetFlag(os.O_RDWR))
	ok, err := lock.TryLock()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return removeRun(dir, takeIdle)
	case err != nil || !ok:
		return err
	}
	defer func() { _ = lock.Unlock() }()
	return removeRun(dir, takeIdle)
}

// takeIdle takes the sandbox in box for removeRun unless its owner runs.
func takeIdle(box string) (func(), error) {
	owner := ownerLock(box)
	ok, err := owner.TryLock()
	if err != nil || !ok {
		return nil, err
	}
	return func() { _ = owner.Unlock() }, nil
}

// removeRun removes the run in dir with its sandboxes, but keeps each
// sandbox whose owner runs, and then the run. take returns a function that
// releases the sandbox once it is removed, or nil for a sandbox to keep. A
// sandbox without a lock of an owner never had one, and goes.
func removeRun(dir string, take func(box string) (release func(), err error)) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	kept := false
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		box := filepath.Join(dir, e.Name())
		release, err := take(box)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			release = func() {}
		case err != nil:
			return err
		case release == nil:
			kept = true
			continue
		}
		err = sandbox.RemoveAll(box)
		release()
		if err != nil {
			return err
		}
	}
	if kept {
		return nil
	}
	return sandbox.RemoveAll(dir)
}

// RemoveWithRun removes the sandbox of a DAG run that ended, and then the
// other sandboxes of the run, unless their owners run, and the run with the
// last.
func (b Box) RemoveWithRun() error {
	if err := sandbox.RemoveAll(b.Dir); err != nil {
		return err
	}
	return removeRun(filepath.Dir(b.Dir), takeIdle)
}

// RemoveFiles removes what the folder keeps of a sandbox: its record first,
// so that a removal that stops halfway leaves no sandbox, and then its files
// and what tells of them.
func (b Box) RemoveFiles() error {
	for _, name := range []string{settingsFile, unsavedFile, usedFile, sizeFile, sandboxDir} {
		if err := sandbox.RemoveAll(filepath.Join(b.Dir, name)); err != nil {
			return err
		}
	}
	return nil
}

// ErrFolderGone tells that the folder of a sandbox was deleted while a
// process waited for one of its locks.
var ErrFolderGone = errors.New("the folder of the sandbox was deleted")

// TakeStart takes the start lock of the sandbox, and waits while another
// process holds it, until ctx is done. A deletion moves the folder to trash/
// while it holds the lock, so a process that waited meanwhile gets the lock
// of a file that moved, or finds no folder; TakeStart then fails with
// ErrFolderGone.
func (b Box) TakeStart(ctx context.Context) (unlock func(), err error) {
	lock := sandbox.NewLock(filepath.Join(b.Dir, startLockFile))
	unlock, err = sandbox.LockWait(ctx, lock)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrFolderGone
	}
	if err != nil {
		return nil, err
	}
	if err := lockedAtPath(lock); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

// tryStart takes the start lock of the sandbox unless another process holds
// it, and returns nil then. Like TakeStart, it fails with ErrFolderGone when
// the folder moved or does not exist.
func (b Box) tryStart() (unlock func(), err error) {
	lock := sandbox.NewLock(filepath.Join(b.Dir, startLockFile))
	ok, err := lock.TryLock()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, ErrFolderGone
	case err != nil || !ok:
		return nil, err
	}
	if err := lockedAtPath(lock); err != nil {
		_ = lock.Unlock()
		return nil, err
	}
	return func() { _ = lock.Unlock() }, nil
}

// lockedAtPath fails with ErrFolderGone unless the file whose lock lock
// holds is still at its path.
func lockedAtPath(lock *flock.Flock) error {
	held, err := lock.Stat()
	if err != nil {
		return err
	}
	at, err := os.Stat(lock.Path())
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return ErrFolderGone
	case err != nil:
		return err
	case !os.SameFile(held, at):
		return ErrFolderGone
	}
	return nil
}

// LockOwner takes the lock of the owner of the sandbox, which an owner that
// ends may still hold, for an owner that starts. It fails with ErrFolderGone
// when a deletion moved the folder meanwhile. The caller keeps the lock while
// it lives: the collector would close its file, which releases the lock.
func (b Box) LockOwner() (*flock.Flock, error) {
	lock := sandbox.NewLock(filepath.Join(b.Dir, ownerLockFile))
	if err := lock.Lock(); err != nil {
		return nil, err
	}
	if err := lockedAtPath(lock); err != nil {
		_ = lock.Unlock()
		return nil, err
	}
	return lock, nil
}

// AwaitOwnerEnd waits until the owner of the sandbox ended.
func (b Box) AwaitOwnerEnd(ctx context.Context) error {
	unlock, err := sandbox.LockWait(ctx, ownerLock(b.Dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	unlock()
	return nil
}

// OwnerLives reports whether an owner holds the lock of the sandbox. It
// takes no lock that an owner would wait for longer than the check.
func (b Box) OwnerLives() (bool, error) {
	lock := flock.New(filepath.Join(b.Dir, ownerLockFile), flock.SetFlag(os.O_RDONLY))
	free, err := lock.TryRLock()
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, err
	case !free:
		return true, nil
	}
	return false, lock.Unlock()
}

// ownerLock returns the lock of the owner of the sandbox in dir. Only the
// owner makes its file, so that no other process makes it in a sandbox that
// is being removed.
func ownerLock(dir string) *flock.Flock {
	return flock.New(filepath.Join(dir, ownerLockFile), flock.SetFlag(os.O_RDWR))
}
