// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package untrusted

import (
	"io/fs"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
)

// fakeProc returns a read func over the given files. A file it does not hold
// does not exist; a nil content is a file that cannot be read.
func fakeProc(files map[string][]byte) func(string) ([]byte, error) {
	return func(name string) ([]byte, error) {
		content, ok := files[name]
		switch {
		case !ok:
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
		case content == nil:
			return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
		}
		return content, nil
	}
}

// sameMaps returns /proc files whose user and group maps are both idMap.
func sameMaps(idMap string) map[string][]byte {
	return map[string][]byte{uidMapFile: []byte(idMap), gidMapFile: []byte(idMap), statusFile: []byte("Name:\tdagu\n")}
}

// The start check of a worker refuses a range that its user namespace does
// not map entirely, as in a container that maps only the IDs 0 to 65535.
func TestCheckIDMaps(t *testing.T) {
	t.Parallel()

	// The range of a worker with sandbox.uid 65500 and
	// worker.max_active_runs 100.
	worker := config.SandboxConfig{Mode: config.SandboxModeUser, UID: 65500, Size: 100}

	require.NoError(t, checkIDMaps(fakeProc(sameMaps("         0          0 4294967295\n")), worker), "the initial namespace maps every ID")
	require.NoError(t, checkIDMaps(fakeProc(sameMaps("0 100000 65550\n65550 300000 50\n")), worker), "a range across two lines")
	require.NoError(t, checkIDMaps(fakeProc(sameMaps("0 0 65536\n")), config.SandboxConfig{Mode: config.SandboxModeUser, UID: 61000, Size: 100}))

	err := checkIDMaps(fakeProc(sameMaps("0 0 65536\n")), worker)
	require.EqualError(t, err, "the range of restricted user IDs 65500-65599 (sandbox.uid 65500) holds 65536, "+
		"which the user namespace of the process does not map as a user ID (/proc/self/uid_map)")

	files := sameMaps("0 0 4294967295\n")
	files[gidMapFile] = []byte("0 0 65550\n65551 65551 100\n")
	require.ErrorContains(t, checkIDMaps(fakeProc(files), worker), "holds 65550, which the user namespace of the process does not map as a group ID (/proc/self/gid_map)")
}

// A map that cannot be read or parsed fails the check. A kernel without user
// namespaces has no map files under a mounted /proc and maps every ID.
func TestCheckIDMapsUnreadable(t *testing.T) {
	t.Parallel()

	cfg := config.SandboxConfig{Mode: config.SandboxModeUser, UID: 61000, Size: 1}

	files := sameMaps("0 0 4294967295\n")
	files[uidMapFile] = nil
	require.ErrorContains(t, checkIDMaps(fakeProc(files), cfg), "check the range of restricted user IDs 61000-61000 (sandbox.uid 61000): open /proc/self/uid_map: permission denied")

	files = sameMaps("0 0 4294967295\n")
	files[gidMapFile] = []byte("0 0\n")
	require.ErrorContains(t, checkIDMaps(fakeProc(files), cfg), `/proc/self/gid_map: invalid line "0 0"`)

	assert.NoError(t, checkIDMaps(fakeProc(map[string][]byte{statusFile: []byte("Name:\tdagu\n")}), cfg))
	assert.ErrorContains(t, checkIDMaps(fakeProc(map[string][]byte{}), cfg), "open /proc/self/uid_map: file does not exist")
}
