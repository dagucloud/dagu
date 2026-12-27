// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build darwin

package vm

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestInodePath checks that the path of an opened program runs the file
// that was opened, and never the one that an upgrade put at its path, and
// that a program replaced before its start fails it.
func TestInodePath(t *testing.T) {
	dir := t.TempDir()
	program := filepath.Join(dir, "program")
	require.NoError(t, os.WriteFile(program, []byte("#!/bin/sh\necho checked\n"), 0o700)) //nolint:gosec // a test program

	f, err := os.Open(program) //nolint:gosec // a test program
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	path, err := inodePath(f)
	require.NoError(t, err)
	out, err := exec.Command(path).Output() //nolint:gosec // a test program
	require.NoError(t, err)
	assert.Equal(t, "checked\n", string(out))

	next := filepath.Join(dir, "next")
	require.NoError(t, os.WriteFile(next, []byte("#!/bin/sh\necho upgraded\n"), 0o700)) //nolint:gosec // a test program
	require.NoError(t, os.Rename(next, program))
	out, err = exec.Command(path).Output() //nolint:gosec // a test program
	assert.Error(t, err)
	assert.Empty(t, out)
	_, err = inodePath(f)
	assert.ErrorContains(t, err, "was replaced")
}
