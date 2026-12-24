// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package vm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestStartAfterDiscard checks that a start that fails after Dagu deleted
// the damaged disk of the sandbox tells of the deleted files: the next start
// finds no disk to tell of. It starts no VM.
func TestStartAfterDiscard(t *testing.T) {
	tests := []struct {
		name string
		// setup makes the start fail after the disk was deleted, before the
		// helper fails it.
		setup func(t *testing.T, dir string)
		want  string
	}{
		{
			name: "helper",
			want: "no VM here",
		},
		{
			// A folder that is not empty, where the new disk goes, cannot be
			// removed.
			name: "new disk",
			setup: func(t *testing.T, dir string) {
				require.NoError(t, os.MkdirAll(filepath.Join(dir, newDiskFile, "folder"), 0o700))
			},
			want: newDiskFile,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			require.NoError(t, os.WriteFile(filepath.Join(dir, diskFile), make([]byte, 1<<20), 0o600))
			programs := failingPrograms(t)
			if tt.setup != nil {
				tt.setup(t, dir)
			}
			_, err := Start(context.Background(), Config{Programs: programs, Dir: dir, CPUs: 1, Memory: 64 << 20, Disk: 1 << 20, Log: io.Discard})
			require.Error(t, err)
			assert.Contains(t, err.Error(), "since Dagu deleted the kept files of the sandbox (the disk holds no file system)")
			assert.Contains(t, err.Error(), tt.want)
			assert.NoFileExists(t, filepath.Join(dir, diskFile))
		})
	}
}

// TestStartWithOtherPrograms checks that a start with programs of another
// release fails before it changes the disk of the sandbox.
func TestStartWithOtherPrograms(t *testing.T) {
	dir := t.TempDir()
	disk := filepath.Join(dir, diskFile)
	require.NoError(t, os.WriteFile(disk, make([]byte, 1<<20), 0o600))
	programs := failingPrograms(t)
	require.NoError(t, os.WriteFile(programs.Kernel(), []byte("another kernel"), 0o600))

	_, err := Start(context.Background(), Config{Programs: programs, Dir: dir, CPUs: 1, Memory: 64 << 20, Disk: 1 << 20, Log: io.Discard})
	require.Error(t, err)
	assert.Contains(t, err.Error(), programs.Kernel()+" has the digest")
	assert.NotContains(t, err.Error(), "deleted the kept files")
	assert.FileExists(t, disk)
}

// failingPrograms writes programs that this build pins until the test ends,
// whose helper fails at once and says "no VM here".
func failingPrograms(t *testing.T) Programs {
	t.Helper()
	p := Programs{Dir: t.TempDir()}
	var digests []string
	for _, f := range []struct{ path, content string }{
		{p.Helper(), "#!/bin/sh\necho no VM here >&2\nexit 1\n"},
		{p.Kernel(), "kernel"},
		{p.Initrd(), "initrd"},
	} {
		require.NoError(t, os.WriteFile(f.path, []byte(f.content), 0o700)) //nolint:gosec // a program of the test
		sum := sha256.Sum256([]byte(f.content))
		digests = append(digests, hex.EncodeToString(sum[:]))
	}
	pinDigests(t, digests[0], digests[1], digests[2])
	return p
}
