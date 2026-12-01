// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package ssh

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An entry of a downloaded directory lands under the destination at its path
// below the source. An entry that a server names outside the source, as a
// parent path or a sibling that shares a prefix, is refused instead of
// written outside the destination.
func TestDownloadPath(t *testing.T) {
	t.Parallel()

	dest := filepath.Join(t.TempDir(), "dest")
	for _, tc := range []struct {
		name, remoteDir, remotePath, want string
	}{
		{name: "Root", remoteDir: "/data", remotePath: "/data", want: dest},
		{name: "File", remoteDir: "/data", remotePath: "/data/a/b.txt", want: filepath.Join(dest, "a", "b.txt")},
		{name: "TrailingSlash", remoteDir: "/data/", remotePath: "/data/b.txt", want: filepath.Join(dest, "b.txt")},
		{name: "Relative", remoteDir: "data", remotePath: "data/b.txt", want: filepath.Join(dest, "b.txt")},
		{name: "ParentOfRelative", remoteDir: "data", remotePath: "../tmp/evil"},
		{name: "ParentOfAbsolute", remoteDir: "/data", remotePath: "/tmp/evil"},
		{name: "SiblingWithPrefix", remoteDir: "/data", remotePath: "/database/x"},
		{name: "DotDotInside", remoteDir: "data", remotePath: "data/../../x"},
		{name: "CurrentDir", remoteDir: ".", remotePath: "a/b.txt", want: filepath.Join(dest, "a", "b.txt")},
		{name: "ParentOfCurrentDir", remoteDir: ".", remotePath: "../x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := downloadPath(tc.remoteDir, tc.remotePath, dest)
			if tc.want == "" {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}
