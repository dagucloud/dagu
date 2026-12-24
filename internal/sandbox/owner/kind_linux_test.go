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
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/sandbox/gvisor"
)

// A copy of the programs in the tests of holdCopy is one file, runsc, that
// holds "runsc".
const fakeRunsc = "runsc"

// fakeCopies makes and checks copies of the fake programs in a folder, and
// counts how often it copies them and reads them.
type fakeCopies struct {
	dir           string
	copies, reads int
}

// hold holds the copy of release, as the first start of an owner does,
// with a verifier of its own.
func (f *fakeCopies) hold(release string) (*heldCopy, error) {
	return holdCopy(context.Background(), f.dir, release, f.at, f.copyTo, &verifier{}, io.Discard)
}

func (f *fakeCopies) copyTo(dir string) error {
	f.copies++
	return os.WriteFile(filepath.Join(dir, fakeRunsc), []byte(fakeRunsc), 0o700) //nolint:gosec // a program of the test
}

func (f *fakeCopies) at(dir string) programs {
	return fakeCopy{dir: dir, reads: &f.reads}
}

type fakeCopy struct {
	dir   string
	reads *int
}

func (c fakeCopy) Paths() ([]string, error) {
	return []string{filepath.Join(c.dir, fakeRunsc)}, nil
}

func (c fakeCopy) Verify() error {
	*c.reads++
	data, err := os.ReadFile(filepath.Join(c.dir, fakeRunsc)) //nolint:gosec // a file of the test
	if err != nil {
		return err
	}
	if string(data) != fakeRunsc {
		return fmt.Errorf("%s holds %q", c.dir, data)
	}
	return nil
}

// change waits out the tick of the clock of change times, as main_test.go
// tells, and writes data in place of runsc in dir.
func change(t *testing.T, dir, data string) {
	t.Helper()
	time.Sleep(20 * time.Millisecond)
	require.NoError(t, os.WriteFile(filepath.Join(dir, fakeRunsc), []byte(data), 0o700)) //nolint:gosec // a program of the test
}

// TestHoldCopy checks that owners of a release share one copy of its
// programs, made once and not read while it stays as it was checked, and
// that a copy of another release goes once no owner holds it.
func TestHoldCopy(t *testing.T) {
	f := &fakeCopies{dir: t.TempDir()}
	first, err := f.hold("a")
	require.NoError(t, err)
	second, err := f.hold("a")
	require.NoError(t, err)
	assert.Equal(t, first.dir, second.dir)
	assert.Equal(t, first.stamp, second.stamp)
	assert.Equal(t, 1, f.copies)
	assert.Zero(t, f.reads, "the copy that copyTo checked is not read")

	other, err := f.hold("b")
	require.NoError(t, err)
	assert.DirExists(t, first.dir, "a copy that an owner holds stays")
	require.NoError(t, first.lock.Unlock())
	require.NoError(t, second.lock.Unlock())
	later, err := f.hold("b")
	require.NoError(t, err)
	assert.NoDirExists(t, first.dir, "a copy that no owner holds goes")
	assert.Equal(t, 2, f.copies)
	require.NoError(t, other.lock.Unlock())
	require.NoError(t, later.lock.Unlock())
}

// TestHoldCopyChanged checks that a copy that changed but still passes, as
// after a change of its mode or a restart of the host, is read once, and
// that the next owner does not read it again.
func TestHoldCopyChanged(t *testing.T) {
	f := &fakeCopies{dir: t.TempDir()}
	held, err := f.hold("a")
	require.NoError(t, err)
	require.NoError(t, held.lock.Unlock())
	change(t, held.dir, fakeRunsc)

	for range 2 {
		held, err = f.hold("a")
		require.NoError(t, err)
		require.NoError(t, held.lock.Unlock())
	}
	assert.Equal(t, 1, f.reads)
	assert.Equal(t, 1, f.copies)
}

// TestHoldCopyFails checks that a copy that fails leaves none that a later
// owner would run.
func TestHoldCopyFails(t *testing.T) {
	f := &fakeCopies{dir: t.TempDir()}
	full := errors.New("the disk is full")
	_, err := holdCopy(context.Background(), f.dir, "a", f.at, func(dir string) error {
		return errors.Join(f.copyTo(dir), full)
	}, &verifier{}, io.Discard)
	require.ErrorIs(t, err, full)
	entries, err := os.ReadDir(f.dir)
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, copyLockFile, entries[0].Name(), "no copy is left, in part or whole")

	held, err := f.hold("a")
	require.NoError(t, err)
	require.NoError(t, held.lock.Unlock())
}

// TestHoldCopyDamaged checks that a copy that no longer verifies, as after
// a write in place, is made again once no owner holds it, and is left to
// the owner that holds it.
func TestHoldCopyDamaged(t *testing.T) {
	f := &fakeCopies{dir: t.TempDir()}
	held, err := f.hold("a")
	require.NoError(t, err)
	require.NoError(t, held.lock.Unlock())
	change(t, held.dir, "")
	held, err = f.hold("a")
	require.NoError(t, err)
	assert.Equal(t, 2, f.copies, "the copy is made again")

	change(t, held.dir, "")
	_, err = f.hold("a")
	require.ErrorContains(t, err, "the owner of a running sandbox holds it")
	assert.Equal(t, 2, f.copies, "the copy that an owner holds stays as it is")
	require.NoError(t, held.lock.Unlock())
	held, err = f.hold("a")
	require.NoError(t, err)
	assert.Equal(t, 3, f.copies, "the copy is made again once no owner holds it")
	require.NoError(t, held.lock.Unlock())
}

// TestStartDamagedCopy checks that a later start that finds the pinned
// copy damaged fails with the error of the copy alone: no install changes
// the copy, so the check of the host adds nothing to it.
func TestStartDamagedCopy(t *testing.T) {
	// The bind of an owner puts the copy at the path of the programs. An
	// empty copy lacks every program.
	programs := gvisor.Programs{Dir: t.TempDir()}
	k := &gvisorKind{programs: programs, pinned: &heldCopy{dir: programs.Dir, lock: newLock(filepath.Join(programs.Dir, useLockFile))}}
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
