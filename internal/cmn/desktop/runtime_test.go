// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package desktop

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/internal/cmn/fileutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A missing Desktop folder and runtime folder are created private, and
// opened as they are afterwards.
func TestOpenRuntimeFolder(t *testing.T) {
	desktopFolder := filepath.Join(t.TempDir(), "Dagu Desktop")
	useFolderAt(t, desktopFolder)

	folder, err := OpenRuntimeFolder()

	require.NoError(t, err)
	assert.Equal(t, filepath.Join(desktopFolder, "run"), folder.Path())
	if runtime.GOOS != "windows" {
		for _, dir := range []string{desktopFolder, folder.Path()} {
			info, err := os.Stat(dir)
			require.NoError(t, err)
			assert.Equal(t, os.FileMode(0o700), info.Mode().Perm(), dir)
		}
	}
	_, err = OpenRuntimeFolder()
	require.NoError(t, err)
}

// A missing runtime folder is no runtime folder to a process that creates
// none, and an existing one is checked as OpenRuntimeFolder checks it.
func TestOpenExistingRuntimeFolder(t *testing.T) {
	desktopFolder := filepath.Join(t.TempDir(), "Dagu Desktop")
	useFolderAt(t, desktopFolder)

	folder, err := OpenExistingRuntimeFolder()

	require.NoError(t, err)
	assert.Nil(t, folder)
	assert.NoDirExists(t, desktopFolder)

	created, err := OpenRuntimeFolder()
	require.NoError(t, err)
	folder, err = OpenExistingRuntimeFolder()
	require.NoError(t, err)
	assert.Equal(t, created.Path(), folder.Path())

	require.NoError(t, os.Remove(created.Path()))
	require.NoError(t, os.Mkdir(created.Path(), 0o750))
	require.NoError(t, os.Chmod(created.Path(), 0o750))
	_, err = OpenExistingRuntimeFolder()
	require.EqualError(t, err, "Runtime folder "+created.Path()+" must be private to this account")
}

// A runtime folder that another account may use is refused. os.Mkdir gives
// the folder what its parent passes on: the mode without the umask, or on
// Windows an access list inherited from the parent, not a protected one.
func TestOpenRuntimeFolderNotPrivate(t *testing.T) {
	run := filepath.Join(usePrivateFolder(t), "run")
	require.NoError(t, os.Mkdir(run, 0o750))
	require.NoError(t, os.Chmod(run, 0o750))

	_, err := OpenRuntimeFolder()

	require.EqualError(t, err, "Runtime folder "+run+" must be private to this account")
}

// A Desktop folder that group or others can write is refused, since they
// could replace the runtime folder, also by a process that creates none.
func TestOpenRuntimeFolderSharedDesktopFolder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the access list of a Windows folder is set in a test of its own")
	}
	folder := useFolder(t)
	require.NoError(t, os.Chmod(folder, 0o770))
	notPrivate := "Runtime folder " + filepath.Join(folder, "run") + " must be private to this account"

	_, err := OpenRuntimeFolder()
	require.EqualError(t, err, notPrivate)
	_, err = OpenExistingRuntimeFolder()
	require.EqualError(t, err, notPrivate)
}

// A runtime folder that is a link is refused, even to a private folder: the
// folder that holds the target may let others replace it.
func TestOpenRuntimeFolderLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("creating a symbolic link needs a privilege on Windows")
	}
	run := filepath.Join(usePrivateFolder(t), "run")
	target := filepath.Join(t.TempDir(), "run")
	require.NoError(t, os.Mkdir(target, 0o700))
	require.NoError(t, os.Symlink(target, run))

	_, err := OpenRuntimeFolder()

	require.EqualError(t, err, "Runtime folder "+run+" must be private to this account")
}

// CheckRuntimeFolder accepts a Desktop folder that does not exist yet, and
// creates nothing.
func TestCheckRuntimeFolderMissing(t *testing.T) {
	desktopFolder := filepath.Join(shortTempDir(t), "D")
	useFolderAt(t, desktopFolder)

	require.NoError(t, CheckRuntimeFolder(testProfileID("a")))
	assert.NoDirExists(t, desktopFolder)
}

// CheckRuntimeFolder refuses what OpenRuntimeFolder refuses, and a socket
// path that the OS cannot take, naming the runtime folder.
func TestCheckRuntimeFolderUnusable(t *testing.T) {
	tests := []struct {
		name    string
		prepare func(t *testing.T) string
	}{
		{
			name: "RuntimeFolderNotPrivate",
			prepare: func(t *testing.T) string {
				run := filepath.Join(usePrivateFolder(t), "run")
				require.NoError(t, os.Mkdir(run, 0o750))
				require.NoError(t, os.Chmod(run, 0o750))
				return run
			},
		},
		{
			name: "SocketPathTooLong",
			prepare: func(t *testing.T) string {
				folder := filepath.Join(t.TempDir(), strings.Repeat("d", socketPathLimit))
				useFolderAt(t, folder)
				return filepath.Join(folder, "run")
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run := tt.prepare(t)

			err := CheckRuntimeFolder(testProfileID("a"))

			var unusable *UnusableRuntimeFolderError
			require.ErrorAs(t, err, &unusable)
			assert.Equal(t, run, unusable.Path)
		})
	}
	openShortRuntimeFolder(t)
	require.NoError(t, CheckRuntimeFolder(testProfileID("a")), "a runtime folder that a server opened")
}

func TestLockProfile(t *testing.T) {
	folder := openRuntimeFolder(t)
	id, other := testProfileID("a"), testProfileID("b")

	first, err := folder.LockProfile(t.Context(), id)
	require.NoError(t, err)

	_, err = folder.LockProfile(t.Context(), id)
	var locked *ProfileLockedError
	require.ErrorAs(t, err, &locked)
	assert.EqualError(t, err, "Another Dagu serves this profile (process "+strconv.Itoa(os.Getpid())+")")

	otherLock, err := folder.LockProfile(t.Context(), other)
	require.NoError(t, err, "each profile has a lock of its own")
	require.NoError(t, otherLock.Unlock())

	require.NoError(t, first.Unlock())
	again, err := folder.LockProfile(t.Context(), id)
	require.NoError(t, err)
	require.NoError(t, again.Unlock())
}

// A start lock waits for its holder to release it, or for its context to
// end.
func TestLockStart(t *testing.T) {
	folder := openRuntimeFolder(t)
	id := testProfileID("a")
	held, err := folder.LockStart(t.Context(), id)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	_, err = folder.LockStart(ctx, id)
	require.ErrorIs(t, err, context.DeadlineExceeded)

	acquired := make(chan error, 1)
	go func() {
		lock, err := folder.LockStart(t.Context(), id)
		if err == nil {
			err = lock.Unlock()
		}
		acquired <- err
	}()
	require.NoError(t, held.Unlock())
	select {
	case err := <-acquired:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the start lock was not taken after its release")
	}
}

func openRuntimeFolder(t *testing.T) *RuntimeFolder {
	t.Helper()
	usePrivateFolder(t)
	folder, err := OpenRuntimeFolder()
	require.NoError(t, err)
	return folder
}

// usePrivateFolder points the Desktop folder at a new folder private to the
// user, as Dagu Desktop creates it. A temporary folder itself may let other
// accounts write it, as on the Windows runners of GitHub.
func usePrivateFolder(t *testing.T) string {
	t.Helper()
	folder := filepath.Join(t.TempDir(), "Dagu Desktop")
	require.NoError(t, fileutil.MkdirPrivate(folder))
	useFolderAt(t, folder)
	return folder
}

// testProfileID returns a profile ID made of digit.
func testProfileID(digit string) ProfileID {
	return ProfileID(strings.Repeat(digit, 64))
}
