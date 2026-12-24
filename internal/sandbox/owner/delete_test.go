// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRemoveFolderWhileStarting checks a deletion of a sandbox without an
// owner while another process tries to start an owner for it, again and
// again, as Open does. That process gets the start lock before the deletion
// and finds the whole sandbox, or finds that the folder moved: it never
// takes the lock in a folder that is being removed.
func TestRemoveFolderWhileStarting(t *testing.T) {
	// Many files make the removal of a folder take a while.
	const files = 2000
	ctx := context.Background()
	for range 3 {
		host := Host{Dir: t.TempDir()}
		dir := filepath.Join(host.Dir, namedDir, "default", "dev")
		require.NoError(t, os.MkdirAll(dir, dirMode))
		for i := range files {
			require.NoError(t, os.WriteFile(filepath.Join(dir, strconv.Itoa(i)), nil, fileMode))
		}
		require.NoError(t, os.WriteFile(filepath.Join(dir, settingsFile), []byte("{}"), fileMode))

		started := make(chan error, 1)
		go func() {
			for {
				unlock, err := takeStart(ctx, dir)
				if err == nil {
					err = whole(dir, files)
					unlock()
				}
				if err != nil {
					started <- err
					return
				}
				// The deletion gets the lock while this process waits.
				time.Sleep(2 * lockPoll)
			}
		}()
		// The deletion tries again while the other process holds the
		// lock, as Delete does.
		var found *bool
		for found == nil {
			err := withDiskLock(ctx, host.Dir, func() (err error) {
				found, err = removeFolder(host.Dir, dir, false)
				return err
			})
			require.NoError(t, err)
			if found == nil {
				require.NoError(t, pause(ctx))
			}
		}
		assert.True(t, *found)
		require.ErrorIs(t, <-started, errFolderGone)
		assert.NoDirExists(t, dir)
	}
}

// A deletion of a sandbox without an owner waits while another process
// holds disk.lock, under which a cleanup empties trash/, where the deletion
// moves the folder.
func TestDeleteWaitsForDiskLock(t *testing.T) {
	host := Host{Dir: t.TempDir()}
	dir := filepath.Join(host.Dir, namedDir, "default", "dev")
	require.NoError(t, os.MkdirAll(dir, dirMode))
	require.NoError(t, os.WriteFile(filepath.Join(dir, settingsFile), []byte("{}"), fileMode))
	lock := newLock(filepath.Join(host.Dir, diskLockFile))
	require.NoError(t, lock.Lock())

	deleted := make(chan error, 1)
	go func() { deleted <- Delete(context.Background(), host, "default", "dev") }()
	select {
	case err := <-deleted:
		t.Fatalf("the deletion did not wait for disk.lock: %v", err)
	case <-time.After(4 * lockPoll):
	}
	assert.DirExists(t, dir)
	require.NoError(t, lock.Unlock())
	require.NoError(t, receive(t, deleted))
	assert.NoDirExists(t, dir)
}

// TestNoNamespaceName checks that a deletion, a stop, and a list refuse a
// name that no namespace can have and change nothing. With ".", the
// sandbox payments would be the folder of the namespace payments, with
// every sandbox in it.
func TestNoNamespaceName(t *testing.T) {
	t.Parallel()
	host := Host{Dir: t.TempDir()}
	dir := filepath.Join(host.Dir, namedDir, "payments", "dev")
	require.NoError(t, os.MkdirAll(dir, dirMode))
	require.NoError(t, os.WriteFile(filepath.Join(dir, settingsFile), []byte("{}"), fileMode))
	ctx := context.Background()
	const refused = `no namespace can have the name "."`

	require.EqualError(t, Delete(ctx, host, ".", "payments"), refused)
	require.EqualError(t, Stop(ctx, host, ".", "payments"), refused)
	_, err := List(ctx, host, ".")
	require.EqualError(t, err, refused)
	assert.DirExists(t, dir)
}

// whole returns nil when the folder dir holds the record of its sandbox
// and all its files.
func whole(dir string, files int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	have := 0
	for _, e := range entries {
		if _, err := strconv.Atoi(e.Name()); err == nil {
			have++
		}
	}
	if _, err := os.Stat(filepath.Join(dir, settingsFile)); err != nil {
		return err
	}
	if have != files {
		return fmt.Errorf("the folder has %d of the %d files of its sandbox", have, files)
	}
	return nil
}
