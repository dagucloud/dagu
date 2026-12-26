// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package client

import (
	"context"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/ownerwire"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// A deletion of a sandbox without an owner waits while another process
// holds disk.lock, under which a cleanup empties trash/, where the deletion
// moves the folder.
func TestDeleteWaitsForDiskLock(t *testing.T) {
	host := storage.Host{Dir: t.TempDir()}
	dir := writeNamed(t, host, storage.Namespace{Name: "default"}, "dev")
	locked, held := make(chan struct{}), make(chan struct{})
	unlock := sync.OnceFunc(func() { close(held) })
	t.Cleanup(unlock)
	go func() {
		_ = storage.Space{Dir: host.Dir}.WithLock(context.Background(), func() error {
			close(locked)
			<-held
			return nil
		})
	}()
	receive(t, locked)

	deleted := make(chan error, 1)
	go func() {
		deleted <- deleteAndWait(context.Background(), host, storage.Namespace{Name: "default"}, "dev")
	}()
	select {
	case err := <-deleted:
		t.Fatalf("the deletion did not wait for disk.lock: %v", err)
	case <-time.After(4 * pausePoll):
	}
	assert.DirExists(t, dir)
	unlock()
	require.NoError(t, receive(t, deleted))
	assert.NoDirExists(t, dir)
}

// A deletion of a sandbox without an owner agrees once the folder of the
// sandbox left its place, so that the sandbox is no longer listed, and its
// Ending tells how the removal of the files went, which can take longer
// than a caller waits.
func TestDeleteRemovesAfterAgreement(t *testing.T) {
	host := storage.Host{Dir: tempDir(t)}
	dir := writeNamed(t, host, storage.Namespace{Name: "default"}, "dev")
	holdFiles(t, host.Dir, storage.Box{Dir: dir}.Files())

	removal, err := Delete(t.Context(), host, storage.Namespace{Name: "default"}, "dev")
	require.NoError(t, err)
	assert.NoDirExists(t, dir)
	infos, err := storage.List(t.Context(), host)
	require.NoError(t, err)
	assert.Empty(t, infos)
	require.ErrorContains(t, removal.Wait(t.Context()), "remove the files of the deleted sandbox")
}

// holdFiles puts a file in dir that no removal of dir can remove until the
// test ends, when it makes every folder of host writable again.
func holdFiles(t *testing.T, host, dir string) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root removes the files of a folder that it may not write")
	}
	locked := filepath.Join(dir, "locked")
	require.NoError(t, os.MkdirAll(locked, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(locked, "file"), nil, 0o600))
	require.NoError(t, os.Chmod(locked, 0o500))
	t.Cleanup(func() {
		_ = filepath.WalkDir(host, func(path string, d fs.DirEntry, err error) error {
			if err == nil && d.IsDir() {
				_ = os.Chmod(path, 0o700)
			}
			return nil
		})
	})
}

// A stop waits for the answer of the owner only until its context ends.
func TestStopEndsWithContext(t *testing.T) {
	host := storage.Host{Dir: tempDir(t)}
	dir := writeNamed(t, host, storage.Namespace{Name: "default"}, "dev")
	// An owner that takes connections and never answers.
	listener, err := storage.Box{Dir: dir}.Listen()
	require.NoError(t, err)
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := listener.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		select {
		case conn := <-accepted:
			_ = conn.Close()
		default:
		}
	})

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	_, err = Stop(ctx, host, storage.Namespace{Name: "default"}, "dev")
	require.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(began), ownerwire.RequestTimeout/2)
}

// TestNamespaceByID checks that the named sandboxes of a namespace belong
// to its ID: two namespaces of one name, one deleted and one created again
// under its name, each have their own sandbox of a name. List shows both,
// each with the name that its sandbox keeps, and a deletion reaches one.
func TestNamespaceByID(t *testing.T) {
	t.Parallel()
	host := storage.Host{Dir: t.TempDir()}
	ctx := context.Background()
	deleted := storage.Namespace{ID: "0b6d1a3e-5c1f-4e7a-9d0b-2f8c1e6a7b3d", Name: "team"}
	created := storage.Namespace{ID: "7f3c2e10-9a4b-4c5d-8e6f-1a2b3c4d5e6f", Name: "team"}
	byDefault := storage.Namespace{Name: "default"}
	oldDev := writeNamed(t, host, deleted, "dev")
	newDev := writeNamed(t, host, created, "dev")
	writeNamed(t, host, byDefault, "dev")
	assert.NotEqual(t, oldDev, newDev)

	infos, err := storage.List(ctx, host)
	require.NoError(t, err)
	var listed []storage.Namespace
	for _, info := range infos {
		assert.Equal(t, "dev", info.Name)
		listed = append(listed, info.Namespace)
	}
	assert.Equal(t, []storage.Namespace{deleted, created, byDefault}, listed)

	require.NoError(t, deleteAndWait(ctx, host, deleted, "dev"))
	assert.NoDirExists(t, oldDev)
	assert.DirExists(t, newDev)
	require.ErrorIs(t, stopAndWait(ctx, host, deleted, "dev"), storage.ErrNotFound)
}

// TestNamespaceFolder checks that a deletion and a stop refuse a namespace
// whose sandboxes have no folder of their own, and change nothing: one
// without an ID but the default one, whose sandboxes would be those of the
// default namespace, and one whose ID is not a UUID, as "." would lead to
// named/. A list refuses a folder of named/ that holds no namespace.
func TestNamespaceFolder(t *testing.T) {
	t.Parallel()
	host := storage.Host{Dir: t.TempDir()}
	box := writeNamed(t, host, storage.Namespace{Name: "default"}, "dev")
	ctx := context.Background()

	for ns, refused := range map[storage.Namespace]string{
		{Name: "payments"}:          `the namespace "payments" has no ID`,
		{ID: ".", Name: "payments"}: `the ID "." of the namespace "payments" is not a UUID`,
		{ID: "0B6D1A3E-5C1F-4E7A-9D0B-2F8C1E6A7B3D", Name: "payments"}: `the ID "0B6D1A3E-5C1F-4E7A-9D0B-2F8C1E6A7B3D" of the namespace "payments" is not a UUID`,
	} {
		require.EqualError(t, deleteAndWait(ctx, host, ns, "dev"), refused)
		require.EqualError(t, stopAndWait(ctx, host, ns, "dev"), refused)
	}
	assert.DirExists(t, box)

	require.NoError(t, os.MkdirAll(filepath.Join(host.Dir, "named", "payments", "dev"), 0o700))
	_, err := storage.List(ctx, host)
	require.EqualError(t, err, "the folder "+filepath.Join(host.Dir, "named", "payments")+" holds no sandboxes of a namespace: its name is neither default nor the ID of a namespace")
}

// writeNamed writes the record of a stopped sandbox name of ns to host, as
// its owner writes it, and returns its folder.
func writeNamed(t *testing.T, host storage.Host, ns storage.Namespace, name string) string {
	t.Helper()
	box, err := host.Named(ns, name)
	require.NoError(t, err)
	require.NoError(t, box.Make())
	set := testSettings()
	require.NoError(t, box.WriteRecord(storage.Record{Image: set.Image, Settings: &set, Namespace: ns.Name}))
	return box.Dir
}
