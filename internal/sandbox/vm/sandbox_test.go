// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package vm

import (
	"context"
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
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, diskFile), make([]byte, 1<<20), 0o600))
	programs := Programs{Dir: t.TempDir()}
	require.NoError(t, os.WriteFile(programs.Helper(), []byte("#!/bin/sh\necho no VM here >&2\nexit 1\n"), 0o700)) //nolint:gosec // a program of the test
	_, err := Start(context.Background(), Config{Programs: programs, Dir: dir, CPUs: 1, Memory: 64 << 20, Disk: 1 << 20, Log: io.Discard})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "since Dagu deleted the kept files of the sandbox (the disk holds no file system)")
	assert.Contains(t, err.Error(), "no VM here")
	assert.NoFileExists(t, filepath.Join(dir, diskFile))
}
