// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gofrs/flock"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// The folder of the sandboxes of a host, Host.Dir:
//
//	images/                     the image store of package image
//	named/<namespace>/<name>/   a named sandbox
//	programs/                   copies of the programs that run sandboxes
//	                            on Linux, which no upgrade replaces
//	    copy.lock               held while a copy is made, and while the
//	                            copies that no owner runs are removed
//	    <release>/              the programs of a release of dagu
//	        use.lock            held shared by each owner that runs them
//	runs.lock                   held while the folder of a run is made, and
//	                            while the folders of ended runs are swept
//	runs/<run>/                 the sandboxes of a DAG run
//	    run.lock                held shared by the process of the run
//	    <settings>/             a sandbox of the run
//
// The folder of a sandbox:
//
//	owner.lock     held by its owner while it lives
//	start.lock     held by the process that starts an owner
//	owner.sock     where the owner takes connections
//	owner.log      what the owner and runsc print
//	settings.json  the settings and the image digest of its files
//	unsaved        why the kept files may lack changes of steps, until a
//	               save keeps them all
//	sandbox/       the files of the sandbox, which its kind keeps
const (
	imagesDir     = "images"
	namedDir      = "named"
	programsDir   = "programs"
	runsDir       = "runs"
	runsLockFile  = "runs.lock"
	runLockFile   = "run.lock"
	ownerLockFile = "owner.lock"
	startLockFile = "start.lock"
	socketFile    = "owner.sock"
	logFile       = "owner.log"
	settingsFile  = "settings.json"
	unsavedFile   = "unsaved"
	sandboxDir    = "sandbox"

	dirMode  = 0o700
	fileMode = 0o600

	// lockPoll is how often a process checks a lock that another holds.
	lockPoll = 50 * time.Millisecond
)

// dial connects to the owner of the sandbox in dir.
func dial(dir string) (net.Conn, error) {
	return sandbox.DialUnix(dir, socketFile)
}

// namedPath returns the folder of the sandbox name in namespace ns.
func namedPath(host Host, ns, name string) (string, error) {
	// Namespaces are checked when they are made; the folder needs only one
	// local name.
	if !filepath.IsLocal(ns) || filepath.Base(ns) != ns {
		return "", fmt.Errorf("the namespace %q cannot name a folder", ns)
	}
	if err := sandbox.CheckName(name); err != nil {
		return "", fmt.Errorf("the sandbox name %q: %w", name, err)
	}
	return filepath.Join(host.Dir, namedDir, ns, name), nil
}

// runPath returns the folder of the sandboxes of a DAG run.
func runPath(host Host, ns string, run ir.DAGRunRef, attempt string) string {
	return filepath.Join(host.Dir, runsDir, key(ns, run.Name, run.ID, attempt))
}

// key returns a name for a folder that stands for parts.
func key(parts ...any) string {
	data, err := json.Marshal(parts)
	if err != nil {
		// Strings and the fields of ir.Sandbox always marshal.
		panic(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:16])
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
	unlock, err := lockWait(ctx, newLock(filepath.Join(host.Dir, runsLockFile)))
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
	lock := newLock(filepath.Join(dir, runLockFile))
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

// lockWait takes lock, and waits while another process holds it, until ctx
// is done.
func lockWait(ctx context.Context, lock *flock.Flock) (unlock func(), err error) {
	ok, err := lock.TryLockContext(ctx, lockPoll)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ctx.Err()
	}
	return func() { _ = lock.Unlock() }, nil
}

// ownerLock returns the lock of the owner of the sandbox in dir. Only the
// owner makes its file, so that no other process makes it in a sandbox that
// is being removed.
func ownerLock(dir string) *flock.Flock {
	return flock.New(filepath.Join(dir, ownerLockFile), flock.SetFlag(os.O_RDWR))
}

// newLock returns the lock of the file at path, which it makes if missing.
func newLock(path string) *flock.Flock {
	return flock.New(path, flock.SetFlag(os.O_CREATE|os.O_RDWR), flock.SetPermissions(fileMode))
}
