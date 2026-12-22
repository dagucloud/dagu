// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

const (
	runtimeFolderName = "run"
	profileLockSuffix = ".lock"
	startLockSuffix   = ".start.lock"
	lockFileMode      = 0o600
	// startLockRetry is how often a process that waits for a start lock
	// tries it again.
	startLockRetry = 50 * time.Millisecond
)

// RuntimeFolder is run/ in the Desktop folder, which holds the locks,
// sockets, and records of each profile of the user.
type RuntimeFolder struct {
	path string
}

// ProfileLockedError reports a profile lock that another process holds.
type ProfileLockedError struct {
	// PID is the process ID of the holder, or zero when it is not known.
	PID int
}

func (e *ProfileLockedError) Error() string {
	if e.PID == 0 {
		return "Another Dagu serves this profile"
	}
	return fmt.Sprintf("Another Dagu serves this profile (process %d)", e.PID)
}

// OpenRuntimeFolder returns the runtime folder of the user who runs the
// process, and creates it and the Desktop folder private when they are
// missing. It fails when the runtime folder is not private to the user, when
// another account can write the Desktop folder, and when the runtime folder
// is on a network file system.
func OpenRuntimeFolder() (*RuntimeFolder, error) {
	return openRuntime(true)
}

// OpenExistingRuntimeFolder returns the runtime folder when it exists, and
// nil when it does not. It creates nothing, and fails as OpenRuntimeFolder
// does on a folder that breaks its rules.
func OpenExistingRuntimeFolder() (*RuntimeFolder, error) {
	return openRuntime(false)
}

func openRuntime(create bool) (*RuntimeFolder, error) {
	folder, err := Folder()
	if err != nil {
		return nil, err
	}
	path := filepath.Join(folder, runtimeFolderName)
	notPrivate := &runtimeFolderError{path: path, problem: "must be private to this account"}
	if !create {
		if _, err := os.Lstat(path); errors.Is(err, fs.ErrNotExist) {
			// A Desktop folder that others could change fails here too, as
			// it would once a runtime folder appears in it.
			if checkExisting(folder, fileutil.CheckOnlyOwnerWrites) != nil {
				return nil, notPrivate
			}
			return nil, nil
		} else if err != nil {
			return nil, err
		}
	}
	if create {
		if err := createPrivate(folder); err != nil {
			return nil, err
		}
	}
	// Nothing is created in a Desktop folder that others could change.
	if fileutil.CheckOnlyOwnerWrites(folder) != nil {
		return nil, notPrivate
	}
	if create {
		if err := createPrivate(path); err != nil {
			return nil, err
		}
	}
	if fileutil.CheckPrivate(path) != nil {
		return nil, notPrivate
	}
	remote, err := fileutil.OnNetworkFileSystem(path)
	if err != nil {
		return nil, err
	}
	if remote {
		return nil, &runtimeFolderError{path: path, problem: "is on a network file system; Dagu Desktop needs a local disk"}
	}
	return &RuntimeFolder{path: path}, nil
}

// CheckRuntimeFolder reports whether a socket server of the profile id could
// use the runtime folder, without creating anything: the Desktop folder and
// the runtime folder follow the rules of OpenRuntimeFolder where they exist,
// the runtime folder is or would be on a local file system, and the path of
// the profile's socket fits the OS. When one is not met, it returns an
// *UnusableRuntimeFolderError.
func CheckRuntimeFolder(id ProfileID) error {
	folder, err := Folder()
	if err != nil {
		return err
	}
	path := filepath.Join(folder, runtimeFolderName)
	if err := checkExisting(folder, fileutil.CheckOnlyOwnerWrites); err != nil {
		return &UnusableRuntimeFolderError{Path: path, Err: err}
	}
	if err := checkExisting(path, fileutil.CheckPrivate); err != nil {
		return &UnusableRuntimeFolderError{Path: path, Err: err}
	}
	remote, err := fileutil.OnNetworkFileSystem(path)
	if err != nil {
		return &UnusableRuntimeFolderError{Path: path, Err: err}
	}
	if remote {
		return &UnusableRuntimeFolderError{Path: path, Err: errors.New("it is on a network file system")}
	}
	if err := checkSocketPath((&RuntimeFolder{path: path}).SocketPath(id)); err != nil {
		return &UnusableRuntimeFolderError{Path: path, Err: err}
	}
	return nil
}

// UnusableRuntimeFolderError reports a runtime folder that a socket server
// could not use.
type UnusableRuntimeFolderError struct {
	// Path is the runtime folder.
	Path string
	// Err is the rule it breaks.
	Err error
}

func (e *UnusableRuntimeFolderError) Error() string {
	return "Runtime folder " + e.Path + " cannot be used: " + e.Err.Error()
}

func (e *UnusableRuntimeFolderError) Unwrap() error {
	return e.Err
}

// checkExisting applies check to dir when dir exists.
func checkExisting(dir string, check func(string) error) error {
	if _, err := os.Lstat(dir); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return check(dir)
}

// runtimeFolderError reports a runtime folder that the process does not use.
type runtimeFolderError struct {
	path    string
	problem string
}

func (e *runtimeFolderError) Error() string {
	return "Runtime folder " + e.path + " " + e.problem
}

// createPrivate creates dir private to the user when it is missing, and
// leaves an existing one as it is.
func createPrivate(dir string) error {
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return fileutil.MkdirPrivate(dir)
}

// Path returns the path of the runtime folder.
func (f *RuntimeFolder) Path() string {
	return f.path
}

// LockProfile takes the profile lock of the profile id, which ends when it
// is released or the process exits. It fails with *ProfileLockedError while
// another holder has the lock.
func (f *RuntimeFolder) LockProfile(ctx context.Context, id ProfileID) (*fileutil.FileLock, error) {
	path := filepath.Join(f.path, id.Key()+profileLockSuffix)
	lock, err := fileutil.TryLockFile(ctx, path, lockFileMode)
	if errors.Is(err, fileutil.ErrLocked) {
		// A holder records itself just after it locks, so the ID can be
		// missing for that moment.
		pid, _ := fileutil.LockHolder(path)
		return nil, &ProfileLockedError{PID: pid}
	}
	if err != nil {
		return nil, err
	}
	if err := lock.RecordHolder(); err != nil {
		_ = lock.Unlock()
		return nil, err
	}
	return lock, nil
}

// LockStart takes the start lock of the profile id, which orders the
// starts, stops, and discovery of the profile. It waits while another holder
// has the lock, until ctx ends. The lock ends when it is released or the
// process exits.
func (f *RuntimeFolder) LockStart(ctx context.Context, id ProfileID) (*fileutil.FileLock, error) {
	path := filepath.Join(f.path, id.Key()+startLockSuffix)
	for {
		lock, err := fileutil.TryLockFile(ctx, path, lockFileMode)
		if !errors.Is(err, fileutil.ErrLocked) {
			return lock, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(startLockRetry):
		}
	}
}
