// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package launcher

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// A process in desktop mode copies its binary once per build, into a folder
// named by the SHA-256 of the binary, owner-only and executable, next to the
// markers that make the copy a desktop binary that dagu upgrade leaves to
// Dagu Desktop.
func TestUseRunBinary(t *testing.T) {
	executable := writeBuild(t, "first build")
	dir := filepath.Join(t.TempDir(), "run-binaries")

	binary := useRunBinary(t, executable, dir)

	sum := sha256.Sum256([]byte("first build"))
	folder := filepath.Join(dir, hex.EncodeToString(sum[:]))
	require.Equal(t, filepath.Join(folder, runBinaryName), binary)
	content, err := os.ReadFile(binary) //nolint:gosec // test-owned file
	require.NoError(t, err)
	assert.Equal(t, "first build", string(content))
	owner, err := os.ReadFile(filepath.Join(folder, "install-owner")) //nolint:gosec // test-owned file
	require.NoError(t, err)
	assert.Equal(t, "managed-copy", strings.TrimSpace(string(owner)))
	assert.FileExists(t, filepath.Join(folder, "desktop-profile"))
	if runtime.GOOS != "windows" {
		info, err := os.Stat(binary)
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	}

	before, err := os.Stat(binary)
	require.NoError(t, err)
	assert.Equal(t, binary, useRunBinary(t, executable, dir), "the same build reuses its copy")
	after, err := os.Stat(binary)
	require.NoError(t, err)
	assert.True(t, os.SameFile(before, after), "the copy is made once")
}

// Starting removes the copies of other builds that no lease holds, whole
// or not, and keeps a copy that a lease holds until the lease ends.
func TestUseRunBinaryRemovesUnleasedCopies(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run-binaries")
	unleased := otherBuild(t, dir, "a", true)
	incomplete := otherBuild(t, dir, "b", false)
	leasedFolder := otherBuild(t, dir, "c", true)
	lease, err := leaseRunBinary(filepath.Join(leasedFolder, runBinaryName))
	require.NoError(t, err)
	unrelated := filepath.Join(dir, "notes")
	require.NoError(t, os.MkdirAll(unrelated, 0o750))

	binary := useRunBinary(t, writeBuild(t, "current build"), dir)

	assert.NoDirExists(t, unleased)
	assert.NoDirExists(t, incomplete)
	assert.FileExists(t, filepath.Join(leasedFolder, runBinaryName))
	assert.DirExists(t, unrelated)
	assert.FileExists(t, binary)

	require.NoError(t, lease.Close())
	removeUnleasedRunBinaries(dir, filepath.Base(filepath.Dir(binary)))
	assert.NoDirExists(t, leasedFolder)
	assert.FileExists(t, binary, "the copy of the current build stays")
}

// A start waits while another process holds the lock of the run-binaries
// folder, so it never removes a copy that the other is making or leasing.
func TestUseRunBinaryWaitsForStoreLock(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run-binaries")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	lock, err := lockStore(dir)
	require.NoError(t, err)
	making := otherBuild(t, dir, "a", false)
	executable := writeBuild(t, "current build")
	releaseRunBinaryLease()
	t.Cleanup(releaseRunBinaryLease)
	done := make(chan error, 1)
	go func() {
		_, err := UseRunBinary(executable, dir)
		done <- err
	}()

	select {
	case err := <-done:
		require.Failf(t, "the start did not wait", "%v", err)
	case <-time.After(300 * time.Millisecond):
	}
	require.DirExists(t, making)
	require.NoError(t, lock.Unlock())
	require.NoError(t, <-done)
	assert.NoDirExists(t, making)
}

// The copy carries the sandbox programs beside the executable, so that a
// sandboxed step of a run finds them beside the binary it runs. A copy made
// by a process without them gets them from the next process that has them,
// and one whose programs differ from those beside the executable, as after
// a crash while they were copied, gets them anew.
func TestUseRunBinaryCopiesPrograms(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "run-binaries")
	bare := writeBuild(t, "build")
	binary := useRunBinary(t, bare, dir)
	copied := filepath.Join(filepath.Dir(binary), sandbox.ProgramsDir)
	assert.NoDirExists(t, copied)

	executable := writeBuild(t, "build")
	programs := filepath.Join(filepath.Dir(executable), sandbox.ProgramsDir)
	require.NoError(t, os.MkdirAll(filepath.Join(programs, "bin"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(programs, "bin", "runsc"), []byte("runsc"), 0o700)) //nolint:gosec // stands in for an executable
	runsc := filepath.Join(copied, "bin", "runsc")
	assertRunsc := func() {
		t.Helper()
		content, err := os.ReadFile(runsc) //nolint:gosec // test-owned file
		require.NoError(t, err)
		assert.Equal(t, "runsc", string(content))
		if runtime.GOOS != "windows" {
			info, err := os.Stat(runsc)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o700), info.Mode().Perm(), "the programs stay executable")
		}
	}
	assert.Equal(t, binary, useRunBinary(t, executable, dir))
	assertRunsc()

	before, err := os.Stat(runsc)
	require.NoError(t, err)
	useRunBinary(t, executable, dir)
	after, err := os.Stat(runsc)
	require.NoError(t, err)
	assert.True(t, os.SameFile(before, after), "programs that are whole are not copied again")

	require.NoError(t, os.Truncate(runsc, 0))
	useRunBinary(t, executable, dir)
	assertRunsc()
}

// useRunBinary calls UseRunBinary and releases the lease it takes when the
// test ends.
func useRunBinary(t *testing.T, executable, dir string) string {
	t.Helper()
	releaseRunBinaryLease()
	binary, err := UseRunBinary(executable, dir)
	require.NoError(t, err)
	t.Cleanup(releaseRunBinaryLease)
	return binary
}

func releaseRunBinaryLease() {
	if lease := runBinaryLease.Swap(nil); lease != nil {
		_ = lease.Close()
	}
}

// writeBuild writes a stand-in for the binary of a build with content.
func writeBuild(t *testing.T, content string) string {
	t.Helper()
	executable := filepath.Join(t.TempDir(), "dagu")
	require.NoError(t, os.WriteFile(executable, []byte(content), 0o700)) //nolint:gosec // stands in for an executable
	return executable
}

// otherBuild makes the folder in dir of a build whose SHA-256 repeats
// digit, with its binary when complete, and returns the folder.
func otherBuild(t *testing.T, dir, digit string, complete bool) string {
	t.Helper()
	folder := filepath.Join(dir, strings.Repeat(digit, 2*sha256.Size))
	require.NoError(t, os.MkdirAll(folder, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "install-owner"), []byte("managed-copy\n"), 0o600))
	if complete {
		require.NoError(t, os.WriteFile(filepath.Join(folder, runBinaryName), []byte("other build"), 0o700)) //nolint:gosec // stands in for an executable
	}
	return folder
}
