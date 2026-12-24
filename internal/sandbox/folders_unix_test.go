// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package sandbox_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
)

// tempDir returns a new folder with no symbolic link in its path, as /tmp
// is one on macOS.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}

// shared returns a list of shared folders, and a new folder that it holds.
func shared(t *testing.T) (sandbox.Folders, string) {
	t.Helper()
	folders := sandbox.NewFolders(tempDir(t))
	dir := tempDir(t)
	share(t, folders, dir)
	return folders, dir
}

func share(t *testing.T, folders sandbox.Folders, path string) {
	t.Helper()
	file, err := folders.Share(path)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

func requireRefused(t *testing.T, err error, link, folder string) {
	t.Helper()
	var linkErr *sandbox.LinkError
	require.ErrorAs(t, err, &linkErr)
	assert.Equal(t, sandbox.LinkError{Link: link, Folder: folder, Shared: true}, *linkErr)
}

const appendFlag = os.O_WRONLY | os.O_CREATE | os.O_APPEND

func TestOpenFile(t *testing.T) {
	t.Run("OpensFile", func(t *testing.T) {
		folders, dir := shared(t)
		path := filepath.Join(dir, "build.log")

		file, err := folders.OpenFile(path, appendFlag, 0o600)
		require.NoError(t, err)
		_, err = file.WriteString("ok")
		require.NoError(t, err)
		require.NoError(t, file.Close())
		data, err := os.ReadFile(path)
		require.NoError(t, err)
		assert.Equal(t, "ok", string(data))
	})
	// The path of a working directory passes through a link that the user
	// made, as /tmp is on macOS.
	t.Run("FollowsLinkOfHost", func(t *testing.T) {
		folders, _ := shared(t)
		dir, project := tempDir(t), tempDir(t)
		require.NoError(t, os.Symlink(project, filepath.Join(dir, "shop")))
		require.NoError(t, os.Symlink("../"+filepath.Base(project)+"/input.txt", filepath.Join(project, "in.txt")))
		require.NoError(t, os.WriteFile(filepath.Join(project, "input.txt"), []byte("input"), 0o600))

		file, err := folders.OpenFile(filepath.Join(dir, "shop", "in.txt"), os.O_RDONLY, 0)
		require.NoError(t, err)
		defer func() { _ = file.Close() }()
		data := make([]byte, 16)
		n, _ := file.Read(data)
		assert.Equal(t, "input", string(data[:n]))
	})
	// A program in a sandbox replaces a file that the host opens with a link
	// to another file of the host.
	t.Run("RefusesLinkInSharedFolder", func(t *testing.T) {
		folders, dir := shared(t)
		host := filepath.Join(tempDir(t), ".bashrc")
		require.NoError(t, os.WriteFile(host, []byte("host"), 0o600))
		path := filepath.Join(dir, "build.log")
		require.NoError(t, os.Symlink(host, path))

		_, err := folders.OpenFile(path, appendFlag, 0o600)
		requireRefused(t, err, path, dir)
		data, err := os.ReadFile(host)
		require.NoError(t, err)
		assert.Equal(t, "host", string(data))
	})
	t.Run("RefusesLinkBelowSharedFolder", func(t *testing.T) {
		folders, dir := shared(t)
		outside := tempDir(t)
		require.NoError(t, os.WriteFile(filepath.Join(outside, "id_ed25519"), []byte("key"), 0o600))
		sub := filepath.Join(dir, "a", "b")
		require.NoError(t, os.MkdirAll(sub, 0o750))
		require.NoError(t, os.Symlink(outside, filepath.Join(sub, "in")))

		_, err := folders.OpenFile(filepath.Join(sub, "in", "id_ed25519"), os.O_RDONLY, 0)
		requireRefused(t, err, filepath.Join(sub, "in"), dir)
	})
	// The link of the user leads into a shared folder, in which a program of
	// the sandbox made a link: the folder counts by what it is, not by the
	// path that reaches it.
	t.Run("RefusesLinkInSharedFolderReachedByLink", func(t *testing.T) {
		folders, dir := shared(t)
		outside, home := tempDir(t), tempDir(t)
		require.NoError(t, os.Symlink(dir, filepath.Join(home, "shop")))
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "web")))

		err := folders.MkdirAll(filepath.Join(home, "shop", "web", "app"), 0o750)
		requireRefused(t, err, filepath.Join(dir, "web"), dir)
		_, err = os.Stat(filepath.Join(outside, "app"))
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
	t.Run("RefusesRelativeLinkOutOfSharedFolder", func(t *testing.T) {
		folders, dir := shared(t)
		require.NoError(t, os.Mkdir(filepath.Join(dir, "src"), 0o750))
		require.NoError(t, os.Symlink("../../../../../../../../etc", filepath.Join(dir, "src", "etc")))

		_, err := folders.OpenFile(filepath.Join(dir, "src", "etc", "hosts"), os.O_RDONLY, 0)
		requireRefused(t, err, filepath.Join(dir, "src", "etc"), dir)
	})
	t.Run("RefusesLoop", func(t *testing.T) {
		folders := sandbox.NewFolders(tempDir(t))
		dir := tempDir(t)
		require.NoError(t, os.Symlink("b", filepath.Join(dir, "a")))
		require.NoError(t, os.Symlink("a", filepath.Join(dir, "b")))

		_, err := folders.OpenFile(filepath.Join(dir, "a"), os.O_RDONLY, 0)
		require.Error(t, err)
		assert.ErrorContains(t, err, "too many levels of symbolic links")
	})
	t.Run("ReportsMissingFile", func(t *testing.T) {
		folders, dir := shared(t)

		_, err := folders.OpenFile(filepath.Join(dir, "missing", "file"), os.O_RDONLY, 0)
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
}

func TestMkdirAll(t *testing.T) {
	t.Run("MakesMissingFolders", func(t *testing.T) {
		folders, dir := shared(t)
		path := filepath.Join(dir, "a", "b")

		require.NoError(t, folders.MkdirAll(path, 0o750))
		require.NoError(t, folders.MkdirAll(path, 0o750))
		info, err := os.Stat(path)
		require.NoError(t, err)
		assert.True(t, info.IsDir())
	})
	t.Run("FollowsLinkOfHost", func(t *testing.T) {
		folders, _ := shared(t)
		dir, project := tempDir(t), tempDir(t)
		require.NoError(t, os.Symlink(project, filepath.Join(dir, "shop")))

		require.NoError(t, folders.MkdirAll(filepath.Join(dir, "shop", "app"), 0o750))
		info, err := os.Stat(filepath.Join(project, "app"))
		require.NoError(t, err)
		assert.True(t, info.IsDir())
	})
	t.Run("RefusesFile", func(t *testing.T) {
		folders, dir := shared(t)
		file := filepath.Join(dir, ".venv")
		require.NoError(t, os.WriteFile(file, nil, 0o600))

		require.ErrorContains(t, folders.MkdirAll(file, 0o750), "not a directory")
	})
}

// An excluded folder of a working directory that no sandbox has used yet:
// below the working directory, no link is followed.
func TestMkdirAllIn(t *testing.T) {
	t.Run("MakesFolder", func(t *testing.T) {
		folders, dir := sandbox.NewFolders(tempDir(t)), tempDir(t)

		require.NoError(t, folders.MkdirAllIn(dir, "web/node_modules", 0o750))
		info, err := os.Stat(filepath.Join(dir, "web", "node_modules"))
		require.NoError(t, err)
		assert.True(t, info.IsDir())
	})
	t.Run("FollowsLinkAbove", func(t *testing.T) {
		folders, home, project := sandbox.NewFolders(tempDir(t)), tempDir(t), tempDir(t)
		require.NoError(t, os.Symlink(project, filepath.Join(home, "shop")))

		require.NoError(t, folders.MkdirAllIn(filepath.Join(home, "shop"), "node_modules", 0o750))
		_, err := os.Stat(filepath.Join(project, "node_modules"))
		require.NoError(t, err)
	})
	t.Run("RefusesLinkBelow", func(t *testing.T) {
		folders, dir, outside := sandbox.NewFolders(tempDir(t)), tempDir(t), tempDir(t)
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "web")))

		err := folders.MkdirAllIn(dir, "web/node_modules", 0o750)
		var linkErr *sandbox.LinkError
		require.ErrorAs(t, err, &linkErr)
		assert.Equal(t, sandbox.LinkError{Link: filepath.Join(dir, "web"), Folder: dir}, *linkErr)
		assert.EqualError(t, err, filepath.Join(dir, "web")+" is a symbolic link, and a path below "+dir+" cannot pass through one")
		_, err = os.Stat(filepath.Join(outside, "node_modules"))
		assert.ErrorIs(t, err, os.ErrNotExist)
	})
	t.Run("RefusesLinkAtName", func(t *testing.T) {
		folders, dir := sandbox.NewFolders(tempDir(t)), tempDir(t)
		require.NoError(t, os.Symlink(tempDir(t), filepath.Join(dir, "node_modules")))

		var linkErr *sandbox.LinkError
		require.ErrorAs(t, folders.MkdirAllIn(dir, "node_modules", 0o750), &linkErr)
	})
}

func TestShare(t *testing.T) {
	t.Run("AddsFolder", func(t *testing.T) {
		folders := sandbox.NewFolders(tempDir(t))
		dir, outside := tempDir(t), tempDir(t)
		require.NoError(t, os.Symlink(outside, filepath.Join(dir, "web")))
		// Before the share, the link is the host's own.
		require.NoError(t, folders.MkdirAll(filepath.Join(dir, "web", "app"), 0o750))

		share(t, folders, dir)
		err := folders.MkdirAll(filepath.Join(dir, "web", "app"), 0o750)
		requireRefused(t, err, filepath.Join(dir, "web"), dir)
	})
	// Another list of the same folder, as of another process, sees the
	// folder.
	t.Run("ListOfHost", func(t *testing.T) {
		host := tempDir(t)
		dir := tempDir(t)
		share(t, sandbox.NewFolders(host), dir)
		require.NoError(t, os.Symlink(tempDir(t), filepath.Join(dir, "web")))

		_, err := sandbox.NewFolders(host).OpenFile(filepath.Join(dir, "web", "x"), os.O_RDONLY, 0)
		requireRefused(t, err, filepath.Join(dir, "web"), dir)
	})
	t.Run("AddsNoFile", func(t *testing.T) {
		folders := sandbox.NewFolders(tempDir(t))
		dir := tempDir(t)
		script := filepath.Join(dir, "script.sh")
		require.NoError(t, os.WriteFile(script, nil, 0o600))
		require.NoError(t, os.Symlink(tempDir(t), filepath.Join(dir, "web")))

		share(t, folders, script)
		require.NoError(t, folders.MkdirAll(filepath.Join(dir, "web", "app"), 0o750))
	})
	t.Run("RefusesLinkInSharedFolder", func(t *testing.T) {
		folders, dir := shared(t)
		link := filepath.Join(dir, "home")
		require.NoError(t, os.Symlink(tempDir(t), link))

		_, err := folders.Share(link)
		requireRefused(t, err, link, dir)
	})
	// Steps of several processes share folders at once.
	t.Run("AtOnce", func(t *testing.T) {
		host := tempDir(t)
		dirs := make([]string, 32)
		for i := range dirs {
			dirs[i] = tempDir(t)
			require.NoError(t, os.Symlink(tempDir(t), filepath.Join(dirs[i], "web")))
		}
		var wg sync.WaitGroup
		for _, dir := range dirs {
			for range 2 {
				wg.Go(func() {
					file, err := sandbox.NewFolders(host).Share(dir)
					if assert.NoError(t, err) {
						_ = file.Close()
					}
				})
			}
		}
		wg.Wait()
		for _, dir := range dirs {
			err := sandbox.NewFolders(host).MkdirAll(filepath.Join(dir, "web", "app"), 0o750)
			requireRefused(t, err, filepath.Join(dir, "web"), dir)
		}
	})
}

// A program of a sandbox swaps a folder of a shared folder with a link to a
// folder of the host while the host opens a file below it. The host opens
// the file of the folder, or fails as the folder moves, but never follows
// the link.
func TestOpenFileRace(t *testing.T) {
	folders, dir := shared(t)
	outside := tempDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(outside, "file"), []byte("host"), 0o600))
	real := filepath.Join(dir, "real")
	require.NoError(t, os.Mkdir(real, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(real, "file"), []byte("sandbox"), 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "link")))
	swap := filepath.Join(dir, "swap")
	require.NoError(t, os.Mkdir(swap, 0o750))

	done := make(chan struct{})
	var wg sync.WaitGroup
	t.Cleanup(func() {
		close(done)
		wg.Wait()
	})
	wg.Go(func() {
		// Renames move the folder and the link in turn to the path that the
		// host opens.
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			default:
			}
			from := real
			if i%2 == 1 {
				from = filepath.Join(dir, "link")
			}
			if err := os.Rename(from, swap+".next"); err != nil {
				continue
			}
			_ = os.Rename(swap, from)
			_ = os.Rename(swap+".next", swap)
		}
	})
	opened, refused := 0, 0
	for range 2000 {
		file, err := folders.OpenFile(filepath.Join(swap, "file"), os.O_RDONLY, 0)
		if err != nil {
			var linkErr *sandbox.LinkError
			if errors.As(err, &linkErr) {
				refused++
			}
			continue
		}
		data := make([]byte, 16)
		n, _ := file.Read(data)
		_ = file.Close()
		require.Equal(t, "sandbox", string(data[:n]))
		opened++
	}
	t.Logf("opened the file of the folder %d times, and refused the link %d times", opened, refused)
}

func TestSweep(t *testing.T) {
	host := tempDir(t)
	folders := sandbox.NewFolders(host)
	// 256 entries make the first sweep due.
	dirs := make([]string, 256)
	for i := range dirs {
		dirs[i] = filepath.Join(tempDir(t), fmt.Sprint(i))
		require.NoError(t, os.Mkdir(dirs[i], 0o750))
		share(t, folders, dirs[i])
	}
	for _, dir := range dirs[:100] {
		require.NoError(t, os.Remove(dir))
	}
	// A folder that took the path of a shared one is another folder.
	require.NoError(t, os.Remove(dirs[100]))
	require.NoError(t, os.Mkdir(dirs[100], 0o750))

	removed, err := folders.Sweep()
	require.NoError(t, err)
	assert.Equal(t, 101, removed)
	entries, err := os.ReadDir(filepath.Join(host, "shared"))
	require.NoError(t, err)
	assert.Len(t, entries, 155)

	// The next sweep is due at twice the entries that stayed.
	removed, err = folders.Sweep()
	require.NoError(t, err)
	assert.Zero(t, removed)
	link := filepath.Join(dirs[200], "web")
	require.NoError(t, os.Symlink(tempDir(t), link))
	_, err = folders.OpenFile(filepath.Join(link, "x"), os.O_RDONLY, 0)
	requireRefused(t, err, link, dirs[200])
}

func TestRemoveAll(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	tree := filepath.Join(dir, "output")
	require.NoError(t, os.MkdirAll(filepath.Join(tree, "sub"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "keep"), nil, 0o600))
	require.NoError(t, os.Symlink(outside, filepath.Join(tree, "sub", "link")))

	require.NoError(t, sandbox.RemoveAll(tree))
	_, err := os.Lstat(tree)
	require.ErrorIs(t, err, os.ErrNotExist)
	_, err = os.Stat(filepath.Join(outside, "keep"))
	require.NoError(t, err)
}
