// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package launcher

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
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
// and returns the copy. The copy is made once for each build. This process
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
