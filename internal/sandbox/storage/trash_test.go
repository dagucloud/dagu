// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package storage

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

	"github.com/dagucloud/dagu/v3/internal/sandbox"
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
				unlock, err := Box{Dir: dir}.TakeStart(ctx)
				if err == nil {
					err = whole(dir, files)
					unlock()
				}
				if err != nil {
					started <- err
					return
				}
				// The deletion gets the lock while this process waits.
				time.Sleep(2 * sandbox.LockPoll)
			}
		}()
		// The deletion tries again while the other process holds the
		// lock, as Delete does.
		var found *bool
		for found == nil {
			err := WithDiskLock(ctx, host.Dir, func() (err error) {
				found, err = removeFolder(host.Dir, dir)
				return err
			})
			require.NoError(t, err)
			if found == nil {
				time.Sleep(sandbox.LockPoll)
			}
		}
		assert.True(t, *found)
		require.ErrorIs(t, <-started, ErrFolderGone)
		assert.NoDirExists(t, dir)
	}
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
