// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/gofrs/flock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestHoldCopy checks that owners of a release share one copy of its
// programs, made once, and that a copy of another release goes once no
// owner holds it.
func TestHoldCopy(t *testing.T) {
	programs := t.TempDir()
	copies := 0
	copyTo := func(dir string) error {
		copies++
		return os.WriteFile(filepath.Join(dir, "runsc"), []byte("runsc"), 0o700) //nolint:gosec // a program of the test
	}
	hold := func(release string) (string, *flock.Flock) {
		t.Helper()
		dir, lock, err := holdCopy(context.Background(), programs, release, copyTo, io.Discard)
		require.NoError(t, err)
		return dir, lock
	}

	first, firstLock := hold("a")
	second, secondLock := hold("a")
	assert.Equal(t, first, second)
	assert.Equal(t, 1, copies)
	data, err := os.ReadFile(filepath.Join(first, "runsc")) //nolint:gosec // a file of the test
	require.NoError(t, err)
	assert.Equal(t, "runsc", string(data))

	_, otherLock := hold("b")
	assert.DirExists(t, first, "a copy that an owner holds stays")
	require.NoError(t, firstLock.Unlock())
	require.NoError(t, secondLock.Unlock())
	_, laterLock := hold("b")
	assert.NoDirExists(t, first, "a copy that no owner holds goes")
	assert.Equal(t, 2, copies)
	require.NoError(t, otherLock.Unlock())
	require.NoError(t, laterLock.Unlock())
}

// TestHoldCopyFails checks that a copy that fails leaves none that a later
// owner would run.
func TestHoldCopyFails(t *testing.T) {
	programs := t.TempDir()
	failed := errors.New("the disk is full")
	_, _, err := holdCopy(context.Background(), programs, "a", func(dir string) error {
		if err := os.WriteFile(filepath.Join(dir, "runsc"), nil, 0o700); err != nil { //nolint:gosec // a program of the test
			return err
		}
		return failed
	}, io.Discard)
	require.ErrorIs(t, err, failed)

	copied := false
	_, lock, err := holdCopy(context.Background(), programs, "a", func(string) error {
		copied = true
		return nil
	}, io.Discard)
	require.NoError(t, err)
	assert.True(t, copied, "a later owner makes the copy")
	require.NoError(t, lock.Unlock())
}
