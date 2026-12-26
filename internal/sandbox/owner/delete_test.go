// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"context"
	"encoding/json"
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
	go func() { deleted <- DeleteAndWait(context.Background(), host, Namespace{Name: "default"}, "dev") }()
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

// TestNamespaceByID checks that the named sandboxes of a namespace belong
// to its ID: two namespaces of one name, one deleted and one created again
// under its name, each have their own sandbox of a name. List shows both,
// each with the name that its sandbox keeps, and a deletion reaches one.
func TestNamespaceByID(t *testing.T) {
	t.Parallel()
	host := Host{Dir: t.TempDir()}
	ctx := context.Background()
	deleted := Namespace{ID: "0b6d1a3e-5c1f-4e7a-9d0b-2f8c1e6a7b3d", Name: "team"}
	created := Namespace{ID: "7f3c2e10-9a4b-4c5d-8e6f-1a2b3c4d5e6f", Name: "team"}
	byDefault := Namespace{Name: "default"}
	oldDev := writeNamed(t, host, deleted, "dev")
	newDev := writeNamed(t, host, created, "dev")
	writeNamed(t, host, byDefault, "dev")
	assert.NotEqual(t, oldDev, newDev)

	infos, err := List(ctx, host)
	require.NoError(t, err)
	var listed []Namespace
	for _, info := range infos {
		assert.Equal(t, "dev", info.Name)
		listed = append(listed, info.Namespace)
	}
	assert.Equal(t, []Namespace{deleted, created, byDefault}, listed)

	require.NoError(t, DeleteAndWait(ctx, host, deleted, "dev"))
	assert.NoDirExists(t, oldDev)
	assert.DirExists(t, newDev)
	require.ErrorIs(t, StopAndWait(ctx, host, deleted, "dev"), ErrNotFound)
}

// TestNamespaceFolder checks that a deletion and a stop refuse a namespace
// whose sandboxes have no folder of their own, and change nothing: one
// without an ID but the default one, whose sandboxes would be those of the
// default namespace, and one whose ID is not a UUID, as "." would lead to
// named/. A list refuses a folder of named/ that holds no namespace.
func TestNamespaceFolder(t *testing.T) {
	t.Parallel()
	host := Host{Dir: t.TempDir()}
	box := writeNamed(t, host, Namespace{Name: "default"}, "dev")
	ctx := context.Background()

	for ns, refused := range map[Namespace]string{
		{Name: "payments"}:          `the namespace "payments" has no ID`,
		{ID: ".", Name: "payments"}: `the ID "." of the namespace "payments" is not a UUID`,
		{ID: "0B6D1A3E-5C1F-4E7A-9D0B-2F8C1E6A7B3D", Name: "payments"}: `the ID "0B6D1A3E-5C1F-4E7A-9D0B-2F8C1E6A7B3D" of the namespace "payments" is not a UUID`,
	} {
		require.EqualError(t, DeleteAndWait(ctx, host, ns, "dev"), refused)
		require.EqualError(t, StopAndWait(ctx, host, ns, "dev"), refused)
	}
	assert.DirExists(t, box)

	require.NoError(t, os.MkdirAll(filepath.Join(host.Dir, namedDir, "payments", "dev"), dirMode))
	_, err := List(ctx, host)
	require.EqualError(t, err, "the folder "+filepath.Join(host.Dir, namedDir, "payments")+" holds no sandboxes of a namespace: its name is neither default nor the ID of a namespace")
}

// writeNamed writes the record of a stopped sandbox name of ns to host, as
// its owner writes it, and returns its folder.
func writeNamed(t *testing.T, host Host, ns Namespace, name string) string {
	t.Helper()
	dir, err := namedPath(host, ns, name)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(dir, dirMode))
	set := testSettings()
	data, err := json.Marshal(record{Image: set.Image, Settings: &set, Namespace: ns.Name})
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, settingsFile), data, fileMode))
	return dir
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
