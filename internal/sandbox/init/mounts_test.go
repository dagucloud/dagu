// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox/wire"
)

// tempDir returns a new folder whose path has no symbolic link.
func tempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}

func TestOpenDirFollowsNoLink(t *testing.T) {
	dir := tempDir(t)
	require.NoError(t, os.Mkdir(filepath.Join(dir, "real"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")))

	_, err := openDir(path.Join(dir, "link"), false)
	assert.ErrorIs(t, err, unix.ELOOP)
	_, err = openDir(path.Join(dir, "link", "made"), true)
	assert.ErrorIs(t, err, unix.ELOOP)
	assert.ErrorContains(t, err, path.Join(dir, "link"), "the error names the link")
	assert.NoDirExists(t, filepath.Join(dir, "real", "made"), "a folder was made through the link")

	fd, err := openDir(path.Join(dir, "real", "a", "b"), true)
	require.NoError(t, err)
	closeFD(fd)
	assert.DirExists(t, filepath.Join(dir, "real", "a", "b"))
}

// TestSharesRefuse checks the shares that init refuses before it mounts
// anything.
func TestSharesRefuse(t *testing.T) {
	dir := tempDir(t)
	s := &shares{root: filepath.Join(dir, "shares")}
	require.NoError(t, os.MkdirAll(filepath.Join(s.root, "1"), 0o755))
	require.NoError(t, os.Symlink("/", filepath.Join(s.root, "link")))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "elsewhere"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dir, "elsewhere"), filepath.Join(dir, "link")))
	work := filepath.Join(dir, "work")

	for _, share := range []wire.Share{
		{Name: "", Path: work},
		{Name: "..", Path: work},
		{Name: "1/a/b", Path: work},
		{Name: "1/..", Path: work},
		{Name: "1/", Path: work},
		{Name: "link/etc", Path: work},
		{Name: "1", Path: "work"},
		{Name: "1", Path: work + "/"},
		{Name: "1", Path: work + "/../etc"},
		{Name: "1", Path: "/"},
		{Name: "1", Path: "/.dagu"},
		{Name: "1", Path: "/.dagu/shares/1"},
		{Name: "1", Path: "/proc/1"},
		{Name: "1", Path: "/sys"},
		{Name: "1", Path: "/dev/net"},
		{Name: "missing", Path: work},
		{Name: "link", Path: work},
		{Name: "1", Path: filepath.Join(dir, "link", "work")},
	} {
		assert.Error(t, s.mount([]wire.Share{share}), "%+v", share)
	}
	assert.NoDirExists(t, work)
	assert.NoDirExists(t, filepath.Join(dir, "elsewhere", "work"), "a folder was made through a link")
}

// TestBindExcludedRefuses checks that an excluded path that is a file or a
// symbolic link fails before anything is kept for it.
func TestBindExcludedRefuses(t *testing.T) {
	dir, keep := tempDir(t), tempDir(t)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), nil, 0o600))
	require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(dir, "link")))
	for _, entry := range []string{"file", "link"} {
		assert.ErrorContains(t, bindExcluded(keep, dir, []string{entry}), "is a file or a symbolic link", entry)
	}
	kept, err := os.ReadDir(keep)
	require.NoError(t, err)
	assert.Empty(t, kept)
}

// privateMounts moves the test to a mount namespace of its own, which ends
// with the test, and returns a folder on a file system of its own. It skips
// the test where the process may not mount, as in CI.
func privateMounts(t *testing.T) string {
	t.Helper()
	// The thread stays locked, so that it ends with the test, and its
	// namespace with it.
	runtime.LockOSThread()
	if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
		t.Skipf("the test mounts folders, which this process may not: %v", err)
	}
	require.NoError(t, unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""))
	root := tempDir(t)
	require.NoError(t, unix.Mount("tmpfs", root, "tmpfs", 0, ""))
	t.Cleanup(func() { _ = unix.Unmount(root, unix.MNT_DETACH) })
	return root
}

// mountCount returns how many mounts the namespace of the test has at p and
// below it.
func mountCount(t *testing.T, p string) int {
	t.Helper()
	info, err := os.ReadFile("/proc/thread-self/mountinfo")
	require.NoError(t, err)
	n := 0
	for line := range strings.Lines(string(info)) {
		point := strings.Fields(line)[4]
		if point == p || strings.HasPrefix(point, p+"/") {
			n++
		}
	}
	return n
}

// TestShares checks that a share shows what the host shared at its path,
// that a path that shows a share already gets no other mount, and that a
// share at or below a path whose folder or file the host removed and made
// again shows the new one.
func TestShares(t *testing.T) {
	root := privateMounts(t)
	s := &shares{root: filepath.Join(root, "shares")}
	// share makes a folder with a file in it, and shareFile a file, that
	// the host shares under a name, as the owner of a sandbox does.
	share := func(name, file string) {
		t.Helper()
		require.NoError(t, os.MkdirAll(filepath.Join(s.root, name), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(s.root, name, file), nil, 0o600))
	}
	shareFile := func(name, content string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(s.root, name), []byte(content), 0o600))
	}
	assertContent := func(p, want string) {
		t.Helper()
		got, err := os.ReadFile(p)
		require.NoError(t, err)
		assert.Equal(t, want, string(got))
	}
	work := filepath.Join(root, "sandbox", "work")
	output := filepath.Join(root, "sandbox", "runs", "output")

	share("1", "old")
	shareFile("output1", "old")
	require.NoError(t, s.mount([]wire.Share{{Name: "1", Path: work}, {Name: "output1", Path: output}}))
	assert.FileExists(t, filepath.Join(work, "old"))
	assertContent(output, "old")

	// A file in a folder of its own, as the VM on a Mac shares a file.
	share("file1", "file")
	inFolder := filepath.Join(root, "sandbox", "runs", "in-folder")
	require.NoError(t, s.mount([]wire.Share{{Name: "file1/file", Path: inFolder}}))
	require.NoError(t, os.WriteFile(inFolder, []byte("written"), 0o600))
	assertContent(filepath.Join(s.root, "file1", "file"), "written")

	// The same folder under another name, and a folder below it.
	require.NoError(t, os.Mkdir(filepath.Join(s.root, "1", "out"), 0o755))
	for name, source := range map[string]string{"same": "1", "below": "1/out"} {
		require.NoError(t, os.Mkdir(filepath.Join(s.root, name), 0o755))
		require.NoError(t, unix.Mount(filepath.Join(s.root, source), filepath.Join(s.root, name), "", unix.MS_BIND, ""))
	}
	mounts := mountCount(t, filepath.Join(root, "sandbox"))
	require.NoError(t, s.mount([]wire.Share{{Name: "below", Path: filepath.Join(work, "out")}, {Name: "same", Path: work}}))
	assert.Equal(t, mounts, mountCount(t, filepath.Join(root, "sandbox")))

	// The host removed the folder and the file, and made them again, while
	// a command is still in the removed folder.
	held, err := os.Open(work)
	require.NoError(t, err)
	defer func() { _ = held.Close() }()
	require.NoError(t, os.RemoveAll(filepath.Join(s.root, "1")))
	require.NoError(t, os.Remove(filepath.Join(s.root, "output1")))
	share("2", "new")
	shareFile("output2", "new")
	require.NoError(t, s.mount([]wire.Share{{Name: "2", Path: work}, {Name: "output2", Path: output}}))
	assert.FileExists(t, filepath.Join(work, "new"))
	assert.NoFileExists(t, filepath.Join(work, "old"))
	assertContent(output, "new")

	// A share of a folder or a file that the host removed, as one made
	// before the host made it again, fails and leaves the shares mounted at
	// its path.
	shareRemoved := func(name string, folder bool) {
		t.Helper()
		removed, shown := filepath.Join(root, "removed", name), filepath.Join(s.root, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(removed), 0o755))
		if folder {
			require.NoError(t, os.Mkdir(removed, 0o755))
			require.NoError(t, os.Mkdir(shown, 0o755))
		} else {
			require.NoError(t, os.WriteFile(removed, nil, 0o600))
			require.NoError(t, os.WriteFile(shown, nil, 0o600))
		}
		require.NoError(t, unix.Mount(removed, shown, "", unix.MS_BIND, ""))
		require.NoError(t, os.Remove(removed))
	}
	shareRemoved("removed", true)
	shareRemoved("removedFile", false)
	mounts = mountCount(t, filepath.Join(root, "sandbox"))
	assert.ErrorContains(t, s.mount([]wire.Share{{Name: "removed", Path: work}}), "the host removed what it shared as removed")
	assert.ErrorContains(t, s.mount([]wire.Share{{Name: "removedFile", Path: output}}), "the host removed what it shared as removedFile")
	assert.Equal(t, mounts, mountCount(t, filepath.Join(root, "sandbox")))
	assert.FileExists(t, filepath.Join(work, "new"))
	assertContent(output, "new")

	// The host removed the folder and made it again, and shares a folder
	// below it.
	require.NoError(t, os.RemoveAll(filepath.Join(s.root, "2")))
	share("web", "page")
	require.NoError(t, s.mount([]wire.Share{{Name: "web", Path: filepath.Join(work, "web")}}))
	assert.FileExists(t, filepath.Join(work, "web", "page"))

	// The same with a folder further below.
	share("3", "file")
	require.NoError(t, s.mount([]wire.Share{{Name: "3", Path: work}}))
	require.NoError(t, os.RemoveAll(filepath.Join(s.root, "3")))
	share("docs", "page")
	require.NoError(t, s.mount([]wire.Share{{Name: "docs", Path: filepath.Join(work, "site", "docs")}}))
	assert.FileExists(t, filepath.Join(work, "site", "docs", "page"))
}

// TestBindExcluded checks that an excluded folder starts empty, keeps what a
// command left for the next command in the same folder only, and leaves the
// host's folder as it was.
func TestBindExcluded(t *testing.T) {
	root := privateMounts(t)
	keep := filepath.Join(root, "keep")
	work, other := filepath.Join(root, "work"), filepath.Join(root, "other")
	for _, dir := range []string{work, other} {
		require.NoError(t, os.MkdirAll(filepath.Join(dir, "node_modules"), 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(dir, "node_modules", "host"), nil, 0o600))
	}
	host, err := os.Open(filepath.Join(work, "node_modules"))
	require.NoError(t, err)
	defer func() { _ = host.Close() }()

	require.NoError(t, bindExcluded(keep, work, []string{"node_modules"}))
	assert.NoFileExists(t, filepath.Join(work, "node_modules", "host"))
	require.NoError(t, os.WriteFile(filepath.Join(work, "node_modules", "left"), nil, 0o600))
	names, err := host.Readdirnames(-1)
	require.NoError(t, err)
	assert.Equal(t, []string{"host"}, names, "the host's folder changed")

	require.NoError(t, bindExcluded(keep, other, []string{"node_modules"}))
	assert.NoFileExists(t, filepath.Join(other, "node_modules", "left"))

	require.NoError(t, unix.Unmount(filepath.Join(work, "node_modules"), 0))
	require.NoError(t, bindExcluded(keep, work, []string{"node_modules"}))
	assert.FileExists(t, filepath.Join(work, "node_modules", "left"))
}
