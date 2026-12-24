// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package owner

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/gofrs/flock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/gvisor"
)

// A copy of the programs in the tests of holdCopy is one file, runsc, that
// holds "runsc".
const fakeRunsc = "runsc"

func copyFakePrograms(dir string) error {
	return os.WriteFile(filepath.Join(dir, fakeRunsc), []byte(fakeRunsc), 0o700) //nolint:gosec // a program of the test
}

func verifyFakePrograms(dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, fakeRunsc)) //nolint:gosec // a file of the test
	if err != nil {
		return err
	}
	if string(data) != fakeRunsc {
		return fmt.Errorf("%s holds %q", dir, data)
	}
	return nil
}

// TestHoldCopy checks that owners of a release share one copy of its
// programs, made once, and that a copy of another release goes once no
// owner holds it.
func TestHoldCopy(t *testing.T) {
	programs := t.TempDir()
	copies := 0
	copyTo := func(dir string) error {
		copies++
		return copyFakePrograms(dir)
	}
	hold := func(release string) (string, *flock.Flock) {
		t.Helper()
		dir, lock, err := holdCopy(context.Background(), programs, release, copyTo, verifyFakePrograms, io.Discard)
		require.NoError(t, err)
		return dir, lock
	}

	first, firstLock := hold("a")
	second, secondLock := hold("a")
	assert.Equal(t, first, second)
	assert.Equal(t, 1, copies)
	require.NoError(t, verifyFakePrograms(first))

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

// TestHoldCopyFails checks that a copy that fails, or that does not verify,
// leaves none that a later owner would run.
func TestHoldCopyFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		copyTo func(dir string) error
		want   string
	}{
		{
			name: "Copy",
			copyTo: func(dir string) error {
				if err := copyFakePrograms(dir); err != nil {
					return err
				}
				return errors.New("the disk is full")
			},
			want: "the disk is full",
		},
		{
			name: "Verify",
			copyTo: func(dir string) error {
				return os.WriteFile(filepath.Join(dir, fakeRunsc), nil, 0o700) //nolint:gosec // a program of the test
			},
			want: `holds ""`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			programs := t.TempDir()
			_, _, err := holdCopy(context.Background(), programs, "a", tc.copyTo, verifyFakePrograms, io.Discard)
			require.ErrorContains(t, err, tc.want)
			entries, err := os.ReadDir(programs)
			require.NoError(t, err)
			require.Len(t, entries, 1)
			assert.Equal(t, copyLockFile, entries[0].Name(), "no copy is left, in part or whole")

			_, lock, err := holdCopy(context.Background(), programs, "a", copyFakePrograms, verifyFakePrograms, io.Discard)
			require.NoError(t, err)
			require.NoError(t, lock.Unlock())
		})
	}
}

// TestHoldCopyDamaged checks that a copy that no longer verifies, as after
// a power loss or a write in place, is made again once no owner holds it,
// and is left to the owner that holds it.
func TestHoldCopyDamaged(t *testing.T) {
	programs := t.TempDir()
	hold := func() (string, *flock.Flock, error) {
		return holdCopy(context.Background(), programs, "a", copyFakePrograms, verifyFakePrograms, io.Discard)
	}
	damage := func(dir string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(dir, fakeRunsc), nil, 0o700)) //nolint:gosec // a program of the test
	}

	dir, lock, err := hold()
	require.NoError(t, err)
	require.NoError(t, lock.Unlock())
	damage(dir)
	_, lock, err = hold()
	require.NoError(t, err)
	require.NoError(t, verifyFakePrograms(dir), "the copy is made again")

	damage(dir)
	_, _, err = hold()
	require.ErrorContains(t, err, "the owner of a running sandbox holds it")
	require.Error(t, verifyFakePrograms(dir), "the copy that an owner holds stays as it is")
	require.NoError(t, lock.Unlock())
	_, lock, err = hold()
	require.NoError(t, err)
	require.NoError(t, verifyFakePrograms(dir), "the copy is made again once no owner holds it")
	require.NoError(t, lock.Unlock())
}

// TestStartDamagedCopy checks that a later start that finds the pinned
// copy damaged fails with the error of the copy alone: no install changes
// the copy, so the check of the host adds nothing to it.
func TestStartDamagedCopy(t *testing.T) {
	// The bind of an owner puts the copy at the path of the programs. An
	// empty copy lacks every program.
	programs := gvisor.Programs{Dir: t.TempDir()}
	k := &gvisorKind{programs: programs, copy: programs, hold: newLock(filepath.Join(programs.Dir, useLockFile))}
	_, err := k.start(context.Background(), machineConfig{})
	require.ErrorContains(t, err, "Dagu makes it again")
	assert.Equal(t, err, withCheck(k, err))
}

// TestCheckExec checks that the folder of the copies must allow programs to
// run. systemd and container runtimes mount /proc noexec.
func TestCheckExec(t *testing.T) {
	require.NoError(t, checkExec("/"))
	require.ErrorContains(t, checkExec("/proc"), "mounted noexec")
}
