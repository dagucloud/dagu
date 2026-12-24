// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package gvisor

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestVerify checks that Verify accepts the programs of this release only:
// each file with the digest that the build pins.
func TestVerify(t *testing.T) {
	tests := []struct {
		name string
		// change changes the programs in dir, which are those of the release.
		change func(t *testing.T, dir string)
		want   string
	}{
		{name: "Pinned", change: func(*testing.T, string) {}},
		{
			name: "Changed",
			change: func(t *testing.T, dir string) {
				writeProgram(t, dir, "gvisor-bin/gvisor_sentry", "another sentry")
			},
			want: "gvisor_sentry has the digest " + digestOf("another sentry") + " instead of " + digestOf("sentry"),
		},
		{
			name: "Missing",
			change: func(t *testing.T, dir string) {
				require.NoError(t, os.Remove(filepath.Join(dir, initFile)))
			},
			want: initFile + " is missing",
		},
		{
			name: "Unpinned init",
			change: func(t *testing.T, _ string) {
				pinned := initSHA256
				initSHA256 = ""
				t.Cleanup(func() { initSHA256 = pinned })
			},
			want: "this build of dagu does not pin the digest of a sandbox init",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			pinPrograms(t, dir, map[string]string{
				runscFile:                            "runsc",
				"gvisor-bin/gvisor_sentry":           "sentry",
				"gvisor-bin/gvisor-sentry-prewarmer": "prewarmer",
				initFile:                             "init",
			})
			tt.change(t, dir)
			err := Programs{Dir: dir}.Verify()
			if tt.want == "" {
				require.NoError(t, err)
				return
			}
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

// pinPrograms writes the programs in dir, with their contents by path, and
// makes this build pin their digests until the test ends.
func pinPrograms(t *testing.T, dir string, programs map[string]string) {
	t.Helper()
	pinnedFiles, pinnedInit := gvisorFiles[runtime.GOARCH], initSHA256
	t.Cleanup(func() { gvisorFiles[runtime.GOARCH], initSHA256 = pinnedFiles, pinnedInit })
	var files []File
	for path, content := range programs {
		writeProgram(t, dir, path, content)
		if path == initFile {
			initSHA256 = digestOf(content)
		} else {
			files = append(files, File{Path: path, SHA256: digestOf(content)})
		}
	}
	gvisorFiles[runtime.GOARCH] = files
}

func writeProgram(t *testing.T, dir, path, content string) {
	t.Helper()
	path = filepath.Join(dir, filepath.FromSlash(path))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o700))
}

func digestOf(content string) string {
	sum := sha256.Sum256([]byte(content))
	return hex.EncodeToString(sum[:])
}
