// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package main

import (
	"os"
	"path/filepath"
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
