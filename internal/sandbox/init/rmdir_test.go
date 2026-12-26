// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"
)

// TestReadPath checks that init reads a path of a program across the end
// of a page, and fails for one that runs into memory that the program
// lacks.
func TestReadPath(t *testing.T) {
	page := os.Getpagesize()
	mem := mapPages(t, 3)
	require.NoError(t, unix.MunmapPtr(unsafe.Pointer(&mem[2*page]), uintptr(page)))
	proc := openSelf(t)

	copy(mem[page-3:], "/a/b\x00")
	got, err := readPath(proc, addressOf(mem, page-3))
	require.NoError(t, err)
	assert.Equal(t, "/a/b", got)

	copy(mem[2*page-2:], "ab")
	_, err = readPath(proc, addressOf(mem, 2*page-2))
	assert.Error(t, err)
}

// TestOpenTarget checks that init finds the folder that a program removes
// as the kernel does: relative to its folder or working directory, or from
// its root, where an absolute path may lead through a link. A relative path
// through a link, and one that ends in . or .., is left to the kernel.
func TestOpenTarget(t *testing.T) {
	dir := tempDir(t)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755))
	require.NoError(t, os.Symlink(filepath.Join(dir, "a"), filepath.Join(dir, "link")))
	base, err := unix.Open(dir, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	require.NoError(t, err)
	t.Cleanup(func() { closeFD(base) })
	proc := openSelf(t)
	var want unix.Stat_t
	require.NoError(t, unix.Stat(filepath.Join(dir, "a", "b"), &want))

	for _, tc := range []struct {
		dirfd int
		path  string
	}{
		{base, "a/b"},
		{base, "a/b/"},
		{base, "a/../a/b"},
		{unix.AT_FDCWD, filepath.Join(dir, "a", "b")},
		{unix.AT_FDCWD, filepath.Join(dir, "link", "b")},
		{base, filepath.Join(dir, "a", "b")},
	} {
		fd, err := openTarget(proc, int32(tc.dirfd), cString(t, tc.path))
		if !assert.NoError(t, err, tc.path) {
			continue
		}
		var st unix.Stat_t
		require.NoError(t, unix.Fstat(fd, &st))
		closeFD(fd)
		assert.Equal(t, [2]uint64{want.Dev, want.Ino}, [2]uint64{st.Dev, st.Ino}, tc.path)
	}
	for _, p := range []string{"link/b", "a/b/.", "a/b/..", ""} {
		_, err := openTarget(proc, int32(base), cString(t, p))
		assert.Error(t, err, p)
	}
}

// TestRemoveExcluded checks that init answers the removal of an excluded
// folder with success while the folder of the sandbox is empty, which then
// stays, and with ENOTEMPTY otherwise.
func TestRemoveExcluded(t *testing.T) {
	dir := tempDir(t)
	fd := openPath(t, dir)
	errno, answered := removeExcluded(fd)
	assert.True(t, answered)
	assert.Zero(t, errno)
	assert.DirExists(t, dir)

	require.NoError(t, os.WriteFile(filepath.Join(dir, "file"), nil, 0o600))
	errno, answered = removeExcluded(fd)
	assert.True(t, answered)
	assert.Equal(t, unix.ENOTEMPTY, errno)
}

// TestHolderRemove checks the host's side of the removal of a folder that
// holds excluded folders: while one of the host's folders is not empty,
// the call fails with ENOTEMPTY and each stays. Once all are empty, init
// removes them and leaves the call to the kernel.
func TestHolderRemove(t *testing.T) {
	host := tempDir(t)
	names := []string{"a", "b"}
	for _, name := range names {
		require.NoError(t, os.Mkdir(filepath.Join(host, name), 0o755))
	}
	file := filepath.Join(host, "b", "file")
	require.NoError(t, os.WriteFile(file, nil, 0o600))
	h := &holder{fd: openPath(t, host)}

	errno, answered := h.remove(names)
	assert.True(t, answered)
	assert.Equal(t, unix.ENOTEMPTY, errno)
	assert.DirExists(t, filepath.Join(host, "a"))
	assert.FileExists(t, file)

	require.NoError(t, os.Remove(file))
	_, answered = h.remove(names)
	assert.False(t, answered)
	for _, name := range names {
		assert.NoDirExists(t, filepath.Join(host, name))
	}
}

// TestRemoveHolder checks the sandbox's side of the removal of a folder
// that holds an excluded folder: init removes the host's folder only while
// the folder holds nothing but the mount of the excluded folder, empty in
// the sandbox, and leaves the call to the kernel either way.
func TestRemoveHolder(t *testing.T) {
	if !inPrivateMounts(t) {
		return
	}
	root := fileSystem(t)
	host, kept, view := filepath.Join(root, "host"), filepath.Join(root, "kept"), filepath.Join(root, "view")
	for _, dir := range []string{filepath.Join(host, "x"), kept, filepath.Join(view, "x")} {
		require.NoError(t, os.MkdirAll(dir, 0o755))
	}
	require.NoError(t, unix.Mount(kept, filepath.Join(view, "x"), "", unix.MS_BIND, ""))
	id, _, err := statID(openPath(t, kept), "")
	require.NoError(t, err)
	h := &holder{fd: openPath(t, host), kept: map[string]fileID{"x": id}}
	target := openPath(t, view)

	for _, other := range []string{filepath.Join(view, "other"), filepath.Join(kept, "file")} {
		require.NoError(t, os.WriteFile(other, nil, 0o600))
		_, answered := removeHolder(target, h)
		assert.False(t, answered, other)
		assert.DirExists(t, filepath.Join(host, "x"), other)
		require.NoError(t, os.Remove(other))
	}
	_, answered := removeHolder(target, h)
	assert.False(t, answered)
	assert.NoDirExists(t, filepath.Join(host, "x"))
}

// TestMayRemove checks that init answers only for a program that may
// remove any folder of a share, as a program of root of the sandbox may.
// One without CAP_DAC_OVERRIDE and CAP_FOWNER, as of another user, is left
// to the kernel.
func TestMayRemove(t *testing.T) {
	var ns unix.Stat_t
	require.NoError(t, unix.Stat("/proc/self/ns/user", &ns))
	r := &removals{userNS: fileID{ns.Dev, ns.Ino}}
	done := make(chan struct{})
	go func() {
		defer close(done)
		// The thread ends with the goroutine, without the capabilities that
		// it drops.
		runtime.LockOSThread()
		task, err := unix.Open("/proc/thread-self", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if !assert.NoError(t, err) {
			return
		}
		defer closeFD(task)
		hdr := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
		var caps [2]unix.CapUserData
		if !assert.NoError(t, unix.Capget(&hdr, &caps[0])) {
			return
		}
		const need = 1<<unix.CAP_DAC_OVERRIDE | 1<<unix.CAP_FOWNER
		assert.Equal(t, caps[0].Effective&need == need, r.mayRemove(task))
		caps[0].Effective &^= need
		if !assert.NoError(t, unix.Capset(&hdr, &caps[0])) {
			return
		}
		assert.False(t, r.mayRemove(task))
	}()
	<-done
}

// TestListenerBusy checks that a program under the filter of init cannot
// add a filter with a listener of its own, which would answer the removals
// in place of init.
func TestListenerBusy(t *testing.T) {
	var first, second error
	done := make(chan struct{})
	go func() {
		defer close(done)
		// The thread ends with the goroutine, with the filters that it has.
		runtime.LockOSThread()
		// Without privilege, a thread adds a filter only without new
		// privileges, as a program of the sandbox may.
		if first = unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); first != nil {
			return
		}
		var listener int
		if listener, first = listenRemovals(); first != nil {
			return
		}
		defer closeFD(listener)
		_, second = listenRemovals()
	}()
	<-done
	require.NoError(t, first)
	assert.ErrorIs(t, second, unix.EBUSY)
}

// openPath opens the folder p as O_PATH until the test ends.
func openPath(t *testing.T, p string) int {
	t.Helper()
	fd, err := unix.Open(p, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	require.NoError(t, err)
	t.Cleanup(func() { closeFD(fd) })
	return fd
}

// mapPages maps n pages of memory that the garbage collector does not move.
func mapPages(t *testing.T, n int) []byte {
	t.Helper()
	mem, err := unix.Mmap(-1, 0, n*os.Getpagesize(), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANON)
	require.NoError(t, err)
	t.Cleanup(func() { _ = unix.Munmap(mem) })
	return mem
}

// cString returns the address of p, ended with a NUL, in memory of its own.
func cString(t *testing.T, p string) uint64 {
	t.Helper()
	mem := mapPages(t, 1)
	copy(mem, p+"\x00")
	return addressOf(mem, 0)
}

func addressOf(mem []byte, i int) uint64 {
	return uint64(uintptr(unsafe.Pointer(&mem[i])))
}

// openSelf opens the folder of this process in /proc, as init opens that of
// a program.
func openSelf(t *testing.T) int {
	t.Helper()
	fd, err := unix.Open("/proc/self", unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	require.NoError(t, err)
	t.Cleanup(func() { closeFD(fd) })
	return fd
}
