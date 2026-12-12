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

// sameMaps returns a /proc/self whose user and group maps are both idMap.
func sameMaps(idMap string) fstest.MapFS {
	return fstest.MapFS{
		uidMapFile: {Data: []byte(idMap)},
		gidMapFile: {Data: []byte(idMap)},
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

// Each map is judged on its own: an absent map file, as on a kernel built
// without user namespaces, maps every ID; a map that cannot be read or
// parsed fails the check; a present map must cover the range.
func TestCheckIDMapsUnreadable(t *testing.T) {
	t.Parallel()

	ids := config.SandboxRange{First: 61000, Size: 1}

	assert.NoError(t, checkIDMaps(fstest.MapFS{}, ids), "no map file")
	for _, absent := range []string{uidMapFile, gidMapFile} {
		proc := sameMaps("0 0 4294967295\n")
		delete(proc, absent)
		assert.NoError(t, checkIDMaps(proc, ids), absent)

		short := sameMaps("0 0 1000\n")
		delete(short, absent)
		assert.ErrorContains(t, checkIDMaps(short, ids), "holds 61000", "the present map still decides: %s", absent)
	}

	for _, denied := range []string{uidMapFile, gidMapFile} {
		err := checkIDMaps(deniedFS{files: sameMaps("0 0 4294967295\n"), denied: denied}, ids)
		require.ErrorContains(t, err, "check the range of restricted user IDs 61000-61000 (sandbox.uid 61000, worker.max_active_runs 1): read /proc/self/"+denied+": open "+denied+": permission denied")
	}

	proc := sameMaps("0 0 4294967295\n")
	proc[gidMapFile] = &fstest.MapFile{Data: []byte("0 0\n")}
	require.ErrorContains(t, checkIDMaps(proc, ids), `/proc/self/gid_map: invalid line "0 0"`)
}
