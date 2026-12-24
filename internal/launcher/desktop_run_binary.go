// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package launcher

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

const (
	// storeLockName names the lock file in the run-binaries folder that
	// orders making, leasing, and removing copies, so a removal never takes
	// a copy that another process makes or leases meanwhile.
	storeLockName = ".lock"
	// storeLockWait bounds how long a process waits for another to finish
	// making or removing copies.
	storeLockWait = 2 * time.Minute
	// storeLockPoll is how often a waiting process tries the lock again.
	storeLockPoll = 50 * time.Millisecond
)

// runBinaryMarkers are the files next to each copy, by name: the copy is a
// desktop binary, and Dagu Desktop, not dagu upgrade, replaces it (Spec 110).
var runBinaryMarkers = map[string]string{
	"desktop-profile": "",
	"install-owner":   "managed-copy\n",
}

var (
	// runBinaryLease is the lease on the copy that launched runs execute,
	// which each launched command inherits.
	runBinaryLease atomic.Pointer[os.File]
	// runProfile is the environment entry that gives each launched command
	// the profile of this process.
	runProfile atomic.Pointer[string]
)

// UseRunBinary readies this process, in desktop mode, to launch runs from a
// copy of executable in dir, the run-binaries folder of the Desktop folder,
// and returns the copy. The copy is made once for each build, with the
// sandbox programs beside executable, which each call checks. This process
// holds a lease on it while it runs and passes the lease to each command it
// launches. It removes the copies of other builds that no lease holds.
func UseRunBinary(executable, dir string) (string, error) {
	// The hash and the copy read one open file, so a replaced executable
	// never lands under the hash of another build.
	source, err := fileutil.Open(executable)
	if err != nil {
		return "", err
	}
	defer func() { _ = source.Close() }()
	sum, err := fileSHA256(source)
	if err != nil {
		return "", err
	}
	if err := fileutil.MkdirPrivate(dir); err != nil {
		return "", err
	}
	lock, err := lockStore(dir)
	if err != nil {
		return "", err
	}
	defer func() { _ = lock.Unlock() }()
	folder := filepath.Join(dir, sum)
	binary := filepath.Join(folder, runBinaryName)
	if err := makeRunBinaryCopy(source, folder, binary); err != nil {
		return "", err
	}
	if err := copyRunPrograms(filepath.Dir(executable), folder); err != nil {
		return "", err
	}
	lease, err := leaseRunBinary(binary)
	if err != nil {
		return "", fmt.Errorf("lease %s: %w", binary, err)
	}
	runBinaryLease.Store(lease)
	removeUnleasedRunBinaries(dir, sum)
	return binary, nil
}

// PassRunProfile gives each command launched afterwards entry, from
// config.RunProfileEnv, so the command uses the config file and every
// folder of this process.
func PassRunProfile(entry string) {
	runProfile.Store(&entry)
}

// withRunProfile returns env with the run profile that this process
// passes, if any.
func withRunProfile(env []string) []string {
	if entry := runProfile.Load(); entry != nil {
		return append(env, *entry)
	}
	return env
}

// lockStore takes the lock of the run-binaries folder dir, waiting while
// another process holds it.
func lockStore(dir string) (*fileutil.FileLock, error) {
	path := filepath.Join(dir, storeLockName)
	deadline := time.Now().Add(storeLockWait)
	for {
		lock, err := fileutil.TryLockFile(context.Background(), path, 0o600)
		if err == nil {
			return lock, nil
		}
		if !errors.Is(err, fileutil.ErrLocked) || time.Now().After(deadline) {
			return nil, fmt.Errorf("lock %s: %w", path, err)
		}
		time.Sleep(storeLockPoll)
	}
}

// makeRunBinaryCopy copies source, from its start, to binary in folder, with
// the markers, unless binary exists. The binary appears last, so a copy
// whose binary exists is whole.
func makeRunBinaryCopy(source *os.File, folder, binary string) error {
	if fileutil.FileExists(binary) {
		return nil
	}
	if err := fileutil.MkdirPrivate(folder); err != nil {
		return err
	}
	for name, content := range runBinaryMarkers {
		if err := fileutil.WriteFileAtomic(filepath.Join(folder, name), []byte(content), 0o600); err != nil {
			return err
		}
	}
	if _, err := source.Seek(0, io.SeekStart); err != nil {
		return err
	}
	return writeFileAtomic(source, binary, 0o700)
}

// copyRunPrograms puts the sandbox programs in the folder from, if any,
// into the copy in folder. It reads the programs of the copy, and makes
// them anew when they are not those of from, as after a crash while they
// were copied, or when the copy lacks them. They appear whole or not at
// all.
func copyRunPrograms(from, folder string) error {
	programs := filepath.Join(from, sandbox.ProgramsDir)
	target := filepath.Join(folder, sandbox.ProgramsDir)
	if _, err := os.Stat(programs); errors.Is(err, fs.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	same, err := holdsTree(target, programs)
	if err != nil || same {
		return err
	}
	temp, err := os.MkdirTemp(folder, sandbox.ProgramsDir+".*.tmp")
	if err != nil {
		return err
	}
	err = copyTree(temp, programs)
	if err == nil {
		err = os.RemoveAll(target)
	}
	if err == nil {
		err = fileutil.Rename(temp, target)
	}
	if err == nil {
		err = fileutil.SyncDir(folder)
	}
	if err != nil {
		_ = os.RemoveAll(temp)
		return fmt.Errorf("copy %s to %s: %w", programs, target, err)
	}
	return nil
}

// holdsTree reports whether the folder dst holds each folder and file of
// the folder src, with the same mode and content.
func holdsTree(dst, src string) (bool, error) {
	same := true
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if same, err = sameEntry(filepath.Join(dst, rel), path, d); err != nil {
			return err
		}
		if !same {
			return fs.SkipAll
		}
		return nil
	})
	return same, err
}

// sameEntry reports whether dst is the folder or the file src, which d
// describes, with the same mode and content.
func sameEntry(dst, src string, d fs.DirEntry) (bool, error) {
	got, err := os.Lstat(dst)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	want, err := d.Info()
	if err != nil {
		return false, err
	}
	switch {
	case got.Mode() != want.Mode():
		return false, nil
	case d.IsDir():
		return true, nil
	case got.Size() != want.Size():
		return false, nil
	}
	gotSum, err := pathSHA256(dst)
	if err != nil {
		return false, err
	}
	wantSum, err := pathSHA256(src)
	return gotSum == wantSum, err
}

// pathSHA256 returns the SHA-256 of the content of the file at path, as
// fileSHA256 does.
func pathSHA256(path string) (string, error) {
	f, err := fileutil.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	return fileSHA256(f)
}

// copyTree copies each folder and file of the folder src into the folder
// dst, with the modes of src, and syncs them, so that they are on the disk
// before a rename makes them appear.
func copyTree(dst, src string) error {
	var dirs []string
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			dirs = append(dirs, target)
			if rel != "." {
				if err := os.Mkdir(target, 0o700); err != nil {
					return err
				}
			}
			// Mkdir and MkdirTemp apply the umask, or a mode of their own.
			return os.Chmod(target, info.Mode())
		case d.Type().IsRegular():
			return copyFileDurable(target, path, info.Mode())
		}
		return fmt.Errorf("%s is neither a folder nor a file", path)
	})
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		if err := fileutil.SyncDir(dir); err != nil {
			return err
		}
	}
	return nil
}

// copyFileDurable copies the file src to the new file dst with the mode,
// and syncs it.
func copyFileDurable(dst, src string, mode os.FileMode) error {
	in, err := fileutil.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // a folder of this process
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	if err == nil {
		err = out.Chmod(mode)
	}
	if err == nil {
		err = fileutil.Sync(out)
	}
	return errors.Join(err, out.Close())
}

// removeUnleasedRunBinaries removes the copy of each build in dir other
// than keep when no lease holds it, whole or not. A copy that a lease holds
// is left for a later start. The caller holds the lock of dir, so no copy is
// being made.
func removeUnleasedRunBinaries(dir, keep string) {
	entries, err := fileutil.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if name := entry.Name(); entry.IsDir() && name != keep && isBuildFolder(name) {
			folder := filepath.Join(dir, name)
			removeUnleased(folder, filepath.Join(folder, runBinaryName))
		}
	}
}

// isBuildFolder reports whether name is the SHA-256 of a build, as the
// folder of its copy is named.
func isBuildFolder(name string) bool {
	_, err := hex.DecodeString(name)
	return err == nil && len(name) == 2*sha256.Size
}

// fileSHA256 returns the lowercase hexadecimal SHA-256 of the content of
// file, which it reads to the end.
func fileSHA256(file *os.File) (string, error) {
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("hash %s: %w", file.Name(), err)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
