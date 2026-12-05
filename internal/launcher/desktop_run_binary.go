// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package launcher

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync/atomic"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
)

// leaseAttempts bounds how often a process makes its copy again after
// another process removed it before the lease held.
const leaseAttempts = 3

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
	sum, err := fileSHA256(executable)
	if err != nil {
		return "", err
	}
	binary, lease, err := leaseRunBinaryCopy(executable, filepath.Join(dir, sum))
	if err != nil {
		return "", err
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

// leaseRunBinaryCopy returns the copy of executable in folder, made when it
// is missing, and a lease on it.
func leaseRunBinaryCopy(executable, folder string) (string, *os.File, error) {
	binary := filepath.Join(folder, runBinaryName)
	var err error
	for range leaseAttempts {
		if err = makeRunBinaryCopy(executable, folder, binary); err != nil {
			return "", nil, err
		}
		var lease *os.File
		lease, err = leaseRunBinary(binary)
		if err == nil {
			return binary, lease, nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			break
		}
	}
	return "", nil, fmt.Errorf("lease %s: %w", binary, err)
}

// makeRunBinaryCopy copies executable to binary in folder, with the markers,
// unless binary exists. The binary appears last, so a copy whose binary
// exists is whole.
func makeRunBinaryCopy(executable, folder, binary string) error {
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
	err := copyFileAtomic(executable, binary, 0o700, fileutil.InstallFile)
	if errors.Is(err, fs.ErrExist) {
		// Another process made the copy first.
		return nil
	}
	return err
}

// removeUnleasedRunBinaries removes the copy of each build in dir other
// than keep when no lease holds it. A copy that a lease holds is left for a
// later start.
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
// the file at path.
func fileSHA256(path string) (string, error) {
	file, err := fileutil.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("hash %s: %w", path, err)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
