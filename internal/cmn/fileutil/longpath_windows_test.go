// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build windows

package fileutil

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// A path past MAX_PATH reaches the Windows API in its extended-length form,
// whatever its spelling, and a shorter one as written. A path already in
// that form keeps even what normalization would drop, as a final period.
func TestLongPathForm(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("d", maxShortPath)
	for _, tc := range []struct{ path, want string }{
		{`C:\short\file.json`, `C:\short\file.json`},
		{`C:\` + long + `\file.json`, `\\?\C:\` + long + `\file.json`},
		{`C:/` + long + `/./x/../file.json`, `\\?\C:\` + long + `\file.json`},
		{`\\server\share\` + long, `\\?\UNC\server\share\` + long},
		{`\\?\C:\` + long, `\\?\C:\` + long},
		{`\\?\C:\` + long + `\head.json.`, `\\?\C:\` + long + `\head.json.`},
	} {
		assert.Equal(t, tc.want, longPath(tc.path), tc.path)
	}
}

// The helpers that call the Windows API with a path work past MAX_PATH
// also where the system does not enable long paths, as the os package
// does. A host that enables them passes either way.
func TestLongPaths(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for len(dir) <= 300 {
		dir = filepath.Join(dir, strings.Repeat("d", 50))
	}

	require.NoError(t, MkdirPrivate(dir))
	requireOwnerOnly(t, longPath(dir))

	file := filepath.Join(dir, "head.json")
	require.NoError(t, WriteFileAtomic(file, []byte("first"), 0o600))
	require.NoError(t, WriteFileAtomic(file, []byte("second"), 0o600))
	data, err := os.ReadFile(file)
	require.NoError(t, err)
	assert.Equal(t, "second", string(data))

	same, err := SameFileSystem(dir, t.TempDir())
	require.NoError(t, err)
	assert.True(t, same)

	readOnly := filepath.Join(dir, "read-only")
	require.NoError(t, os.Mkdir(readOnly, 0o700))
	p, err := syscall.UTF16PtrFromString(longPath(readOnly))
	require.NoError(t, err)
	attrs, err := syscall.GetFileAttributes(p)
	require.NoError(t, err)
	require.NoError(t, syscall.SetFileAttributes(p, attrs|syscall.FILE_ATTRIBUTE_READONLY))
	require.NoError(t, Remove(readOnly))
	_, err = os.Stat(readOnly)
	require.ErrorIs(t, err, os.ErrNotExist)
}
