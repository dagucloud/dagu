// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package sandbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"golang.org/x/sys/unix"
)

// Spec 103, "Pool of restricted users". An isolated step holds a restricted
// user of the range by the lock file of its ID in lockDir, from Begin to End.
// Each Dagu process of the host takes the locks there, so an ID that one
// process holds is busy for the others. A step on a private folder of a run
// first takes the lock of that folder, so that the steps on one folder take
// turns across processes. The order is the gate of the run, the slot of the
// process, the folder, then the ID: a holder waits only for what comes later.

// lockDir holds the lock files of the restricted users of the host.
const lockDir = "/run/dagu"

// lockPoll is the interval between two tries of a lock that another holder
// has.
const lockPoll = 100 * time.Millisecond

var (
	// slot holds one token: the process runs one sandboxed agent step at a
	// time.
	slot = make(chan struct{}, 1)

	outOfUseMu sync.Mutex
	// outOfUse holds the lock file of each ID that a step left unsafe. The
	// lock stays until the process exits, so no step of any process takes
	// the ID.
	outOfUse = map[uint32]*os.File{}
)

// keepOutOfUse keeps the lock of the ID uid until the process exits.
func keepOutOfUse(uid uint32, lock *os.File) {
	outOfUseMu.Lock()
	defer outOfUseMu.Unlock()
	outOfUse[uid] = lock
}

// isOutOfUse reports whether a step of this process left the ID uid unsafe.
func isOutOfUse(uid uint32) bool {
	outOfUseMu.Lock()
	defer outOfUseMu.Unlock()
	_, ok := outOfUse[uid]
	return ok
}

// acquireSlot waits for the end of the sandboxed agent step that the process
// runs, until ctx ends.
func acquireSlot(ctx context.Context, log io.Writer) error {
	select {
	case slot <- struct{}{}:
		return nil
	default:
	}
	writeLine(log, WaitingLine)
	select {
	case slot <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// takeID takes a free ID of ids for a step and returns it with its lock. An
// ID is free when no Dagu process of the host holds its lock and this process
// does not keep it out of use. A free ID that fails the checks of assignment
// (checkAssignment) is refused, and the next one is tried. While no ID is
// free and another holder has one, it waits until ctx ends. When no ID can
// become free, the error names each ID that is out of use or refused, and
// the range.
func takeID(ctx context.Context, ids config.SandboxRange, log io.Writer) (uint32, *os.File, error) {
	refused := map[uint32]error{}
	waited := false
	for {
		busy := false
		for n := range ids.Size {
			uid := ids.First + n
			if _, ok := refused[uid]; ok || isOutOfUse(uid) {
				continue
			}
			if err := ctx.Err(); err != nil {
				return 0, nil, err
			}
			lock, err := tryLockID(uid)
			if err != nil {
				return 0, nil, err
			}
			if lock == nil {
				busy = true
				continue
			}
			err = checkAssignment(ctx, uid)
			// A step whose ctx ended takes no ID, and a probe that the end
			// of ctx stopped refuses none.
			if ctxErr := ctx.Err(); ctxErr != nil {
				unlockID(lock)
				return 0, nil, ctxErr
			}
			if err != nil {
				unlockID(lock)
				refused[uid] = err
				continue
			}
			return uid, lock, nil
		}
		if !busy {
			return 0, nil, exhausted(ids, refused)
		}
		if !waited {
			writeLine(log, WaitingLine)
			waited = true
		}
		select {
		case <-ctx.Done():
			return 0, nil, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// checkAssignment checks that a step can run as the ID uid: the ID is no
// account or group of the host, and a child process can switch to it until
// ctx ends.
func checkAssignment(ctx context.Context, uid uint32) error {
	if err := checkFreeID(uid, hostAccounts); err != nil {
		return err
	}
	return checkSwitch(ctx, uid, uid)
}

// exhausted is the error of a range whose every ID is out of use or refused.
func exhausted(ids config.SandboxRange, refused map[uint32]error) error {
	var reasons []string
	for n := range ids.Size {
		uid := ids.First + n
		if err, ok := refused[uid]; ok {
			reasons = append(reasons, fmt.Sprintf("%d is refused: %v", uid, err))
		} else {
			reasons = append(reasons, fmt.Sprintf("%d is out of use until the process exits", uid))
		}
	}
	return fmt.Errorf("no restricted user of the range %s can become free: %s", ids, strings.Join(reasons, "; "))
}

// probeSwitch checks that a child process can switch to a free ID of ids,
// which it holds while the probe runs, so that the end of an isolated step,
// which stops every process of its user, cannot stop the probe. When
// isolated steps of Dagu processes hold every ID, it probes nothing and
// reports false. It fails when the process cannot use lockDir.
func probeSwitch(ids config.SandboxRange) (bool, error) {
	for n := range ids.Size {
		uid := ids.First + n
		lock, err := tryLockID(uid)
		if err != nil {
			return false, err
		}
		if lock == nil {
			continue
		}
		err = checkSwitch(context.Background(), uid, uid)
		unlockID(lock)
		return true, err
	}
	return false, nil
}

// privateLockDir makes the folder, or checks the folder that exists: a folder
// of the user of the worker, not a link, with no access for the group or
// others.
func privateLockDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if uid, _ := ownerOf(info); !info.IsDir() || uid != os.Geteuid() || info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("the folder %s must be a folder of the user of the worker with the mode 0700", dir)
	}
	return nil
}

// tryLockID takes the lock file of the ID uid in lockDir without waiting. It
// returns nil when another holder has the lock, also another lock of this
// process. The file belongs to the user of the worker; a file of another
// owner or a link fails.
func tryLockID(uid uint32) (*os.File, error) {
	if err := privateLockDir(lockDir); err != nil {
		return nil, fmt.Errorf("the lock folder of the restricted users: %w", err)
	}
	path := filepath.Join(lockDir, "sandbox-"+strconv.FormatUint(uint64(uid), 10)+".lock")
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0o600) // #nosec G304 -- a fixed name in a folder of the worker.
	if err != nil {
		return nil, fmt.Errorf("open the lock file %s: %w", path, err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("read the lock file %s: %w", path, err)
	}
	if owner, _ := ownerOf(info); !info.Mode().IsRegular() || owner != os.Geteuid() {
		_ = file.Close()
		return nil, fmt.Errorf("the lock file %s does not belong to the user of the worker", path)
	}
	err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB) // #nosec G115 -- a file descriptor fits in int.
	if err == nil {
		return file, nil
	}
	_ = file.Close()
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EINTR) {
		return nil, nil
	}
	return nil, fmt.Errorf("lock the file %s: %w", path, err)
}

// unlockID releases a lock of tryLockID.
func unlockID(file *os.File) {
	_ = unix.Flock(int(file.Fd()), unix.LOCK_UN) // #nosec G115 -- a file descriptor fits in int.
	_ = file.Close()
}

// lockRunFolder takes the lock of the private folder of the run that place
// opened, and waits until ctx ends while an isolated step of another process
// holds it.
func (iso *isolation) lockRunFolder(ctx context.Context, log io.Writer) error {
	folder := iso.runFolder
	fd, err := unix.Openat(folder.fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return stepError(iso.step, "open the private folder", folder.path, err)
	}
	file := os.NewFile(uintptr(fd), folder.path) // #nosec G115 -- a file descriptor is not negative.
	if err := flockWait(ctx, fd, unix.LOCK_EX, log); err != nil {
		_ = file.Close()
		return stepError(iso.step, "lock the private folder", folder.path, err)
	}
	iso.folderLock = file
	return nil
}

// ShareFolder takes a shared lock of the private folder of a run, which a
// sandboxed agent step of any process holds alone, and waits until ctx ends
// while one does. Inside a sandboxed agent step, such as in a child run of
// its tool call, it takes no lock: that step holds the folder until the
// child run ends. It returns the func that releases the lock.
func ShareFolder(ctx context.Context, privateDir string, log io.Writer) (func(), error) {
	if _, inside := ctx.Value(ancestorKey{}).(string); inside || privateDir == "" {
		return func() {}, nil
	}
	// The folder resolves and passes the checks of openStable, as the
	// private folder of Begin does.
	real, err := filepath.EvalSymlinks(privateDir)
	if err != nil {
		return nil, fmt.Errorf("resolve the private folder %s: %w", privateDir, err)
	}
	pathFD, err := openStable(real, os.Geteuid(), false)
	if err != nil {
		return nil, fmt.Errorf("open the private folder %s: %w", privateDir, err)
	}
	fd, err := unix.Openat(pathFD, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	_ = unix.Close(pathFD)
	if err != nil {
		return nil, fmt.Errorf("open the private folder %s: %w", privateDir, err)
	}
	if err := flockWait(ctx, fd, unix.LOCK_SH, log); err != nil {
		_ = unix.Close(fd)
		return nil, fmt.Errorf("lock the private folder %s: %w", privateDir, err)
	}
	return func() { _ = unix.Close(fd) }, nil
}

// flockWait takes the lock how of the file fd, and waits until ctx ends while
// another holder has a lock that conflicts. It writes WaitingFolderLine once
// when it waits.
func flockWait(ctx context.Context, fd, how int, log io.Writer) error {
	waited := false
	for {
		err := unix.Flock(fd, how|unix.LOCK_NB)
		if err == nil {
			return nil
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EINTR) {
			return err
		}
		if !waited {
			writeLine(log, WaitingFolderLine)
			waited = true
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// checkMarkers fails when the private folder of the run holds the marker of
// a work directory that a step did not give back safely, in any process: no
// step gets access to the folder, so that it reaches no residue of that step
// (Spec 103, "When cleanup fails").
func (iso *isolation) checkMarkers() error {
	folder := iso.runFolder
	fd, err := unix.Openat(folder.fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return stepError(iso.step, "read the private folder", folder.path, err)
	}
	dir := os.NewFile(uintptr(fd), folder.path) // #nosec G115 -- a file descriptor is not negative.
	defer func() { _ = dir.Close() }()
	names, err := dir.Readdirnames(-1)
	if err != nil {
		return stepError(iso.step, "read the private folder", folder.path, err)
	}
	for _, name := range names {
		if work, ok := strings.CutSuffix(name, handoffSuffix); ok {
			return fmt.Errorf("agent step %q: %w", iso.step, notGivenBack(filepath.Join(folder.path, work), filepath.Join(folder.path, name)))
		}
	}
	return nil
}

// release gives back what the step holds: its restricted user, the lock of
// the private folder of the run and the slot of the process. An err that
// wraps ErrRunAborted left the restricted user unsafe, which stays out of
// use until the process exits.
func (iso *isolation) release(err error) {
	if iso.idLock != nil {
		if errors.Is(err, ErrRunAborted) {
			keepOutOfUse(iso.uid, iso.idLock)
		} else {
			unlockID(iso.idLock)
		}
		iso.idLock = nil
	}
	if iso.folderLock != nil {
		_ = iso.folderLock.Close()
		iso.folderLock = nil
	}
	<-slot
}
