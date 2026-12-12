// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package untrusted

import (
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
)

// sameMaps returns a /proc/self of a kernel with user namespaces whose user
// and group maps are both idMap.
func sameMaps(idMap string) fstest.MapFS {
	return fstest.MapFS{
		uidMapFile: {Data: []byte(idMap)},
		gidMapFile: {Data: []byte(idMap)},
		"status":   {Data: []byte("Name:\tdagu\n")},
		"ns/user":  {Data: []byte{}},
	}
}

// deniedFS is a /proc/self whose file denied cannot be opened.
type deniedFS struct {
	files  fstest.MapFS
	denied string
}

func (d deniedFS) Open(name string) (fs.File, error) {
	if name == d.denied {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}
	}
	return d.files.Open(name)
}

// The start check of a worker refuses a range that its user namespace does
// not map entirely, as in a container that maps only the IDs 0 to 65535.
func TestCheckIDMaps(t *testing.T) {
	t.Parallel()

	worker := config.SandboxRange{First: 65500, Size: 100}

	require.NoError(t, checkIDMaps(sameMaps("         0          0 4294967295\n"), worker), "the initial namespace maps every ID")
	require.NoError(t, checkIDMaps(sameMaps("0 100000 65550\n65550 300000 50\n"), worker), "a range across two lines")
	require.NoError(t, checkIDMaps(sameMaps("0 0 65536\n"), config.SandboxRange{First: 61000, Size: 100}))

	err := checkIDMaps(sameMaps("0 0 65536\n"), worker)
	require.EqualError(t, err, "the range of restricted user IDs 65500-65599 (sandbox.uid 65500, worker.max_active_runs 100) holds 65536, "+
		"which the user namespace of the process does not map as a user ID (/proc/self/uid_map)")

	proc := sameMaps("0 0 4294967295\n")
	proc[gidMapFile] = &fstest.MapFile{Data: []byte("0 0 65550\n65551 65551 100\n")}
	require.ErrorContains(t, checkIDMaps(proc, worker), "holds 65550, which the user namespace of the process does not map as a group ID (/proc/self/gid_map)")

	require.ErrorContains(t, checkIDMaps(sameMaps(""), worker), "holds 65500", "an empty map maps no ID")
	require.Error(t, checkIDMaps(sameMaps("0 0 4294967295\n"), config.SandboxRange{First: 61000}), "an empty range is no usable range")
}

// A map that cannot be read or parsed fails the check. Only a kernel without
// user namespaces, whose mounted /proc/self has neither the maps nor ns/user,
// maps every ID without a map.
func TestCheckIDMapsUnreadable(t *testing.T) {
	t.Parallel()

	ids := config.SandboxRange{First: 61000, Size: 1}

	err := checkIDMaps(deniedFS{files: sameMaps("0 0 4294967295\n"), denied: uidMapFile}, ids)
	require.ErrorContains(t, err, "check the range of restricted user IDs 61000-61000 (sandbox.uid 61000, worker.max_active_runs 1): read /proc/self/uid_map: open uid_map: permission denied")

	proc := sameMaps("0 0 4294967295\n")
	proc[gidMapFile] = &fstest.MapFile{Data: []byte("0 0\n")}
	require.ErrorContains(t, checkIDMaps(proc, ids), `/proc/self/gid_map: invalid line "0 0"`)

	noUserNamespaces := fstest.MapFS{"status": {Data: []byte("Name:\tdagu\n")}}
	assert.NoError(t, checkIDMaps(noUserNamespaces, ids))

	// A missing map is not read as a full map when /proc/self is missing, has
	// ns/user, or cannot show whether ns/user exists.
	hidden := sameMaps("0 0 4294967295\n")
	delete(hidden, uidMapFile)
	for name, proc := range map[string]fs.FS{
		"no proc":        fstest.MapFS{},
		"user namespace": hidden,
		"ns denied":      deniedFS{files: noUserNamespaces, denied: "ns/user"},
	} {
		assert.ErrorContains(t, checkIDMaps(proc, ids), "read /proc/self/uid_map", name)
	}
}
