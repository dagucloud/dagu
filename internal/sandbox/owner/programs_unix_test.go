// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package owner

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// countedPrograms are programs whose Verify counts its calls, calls
// during if it is set, and fails with err.
type countedPrograms struct {
	paths  []string
	err    error
	during func()
	calls  int
}

func (p *countedPrograms) Paths() ([]string, error) { return p.paths, nil }

func (p *countedPrograms) Verify() error {
	p.calls++
	if p.during != nil {
		p.during()
	}
	return p.err
}

// newCountedPrograms makes two programs in dir, the second behind a
// symbolic link, and a file that the link can lead to instead.
func newCountedPrograms(t *testing.T, dir string) *countedPrograms {
	t.Helper()
	for _, name := range []string{"helper", "initrd-1", "initrd-2"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("release 1"), 0o700))
	}
	require.NoError(t, os.Symlink("initrd-1", filepath.Join(dir, "initrd")))
	// Linux records the change time of a file at the tick of its clock,
	// every 10 ms at most. The programs are older than a tick, as installed
	// programs are, so that a change sets another change time.
	time.Sleep(20 * time.Millisecond)
	return &countedPrograms{paths: []string{filepath.Join(dir, "helper"), filepath.Join(dir, "initrd")}}
}

// TestVerifyProgramsChanged checks that the programs are read once while
// they stay as they are, and again once one of them changed, also when the
// caller knows their stamp of before the change.
func TestVerifyProgramsChanged(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// change changes the programs in dir.
		change func(t *testing.T, dir string)
		// read tells that the check after the change reads the programs.
		read bool
	}{
		{name: "Unchanged", change: func(*testing.T, string) {}},
		{
			name: "WrittenInPlace",
			change: func(t *testing.T, dir string) {
				require.NoError(t, os.WriteFile(filepath.Join(dir, "helper"), []byte("release 2"), 0o700))
			},
			read: true,
		},
		{
			name: "Replaced",
			change: func(t *testing.T, dir string) {
				next := filepath.Join(dir, "helper.next")
				require.NoError(t, os.WriteFile(next, []byte("release 2"), 0o700))
				require.NoError(t, os.Rename(next, filepath.Join(dir, "helper")))
			},
			read: true,
		},
		{
			name: "LinkRetargeted",
			change: func(t *testing.T, dir string) {
				link := filepath.Join(dir, "initrd")
				require.NoError(t, os.Remove(link))
				require.NoError(t, os.Symlink("initrd-2", link))
			},
			read: true,
		},
		{
			name: "ModeChanged",
			change: func(t *testing.T, dir string) {
				require.NoError(t, os.Chmod(filepath.Join(dir, "helper"), 0o755))
			},
			read: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			p := newCountedPrograms(t, dir)
			var v verifier
			before, err := v.verify(p, "")
			require.NoError(t, err)
			require.Equal(t, 1, p.calls)

			tt.change(t, dir)
			after, err := v.verify(p, before)
			require.NoError(t, err)
			if tt.read {
				assert.Equal(t, 2, p.calls, "the changed programs are read again")
				assert.NotEqual(t, before, after)
			} else {
				assert.Equal(t, 1, p.calls, "the same programs are read once")
				assert.Equal(t, before, after)
			}
		})
	}
}

// TestVerifyProgramsKnown checks that a process that never checked the
// programs reads none whose stamp it was given, as an owner trusts the
// check of the dagu that asked for the sandbox.
func TestVerifyProgramsKnown(t *testing.T) {
	t.Parallel()
	p := newCountedPrograms(t, t.TempDir())
	var asking, serving verifier
	stamp, err := asking.verify(p, "")
	require.NoError(t, err)

	got, err := serving.verify(p, stamp)
	require.NoError(t, err)
	assert.Equal(t, stamp, got)
	assert.Equal(t, 1, p.calls)
}

// TestVerifyProgramsFailed checks that a failed check is not remembered:
// each check of programs that fail reads them, until one passes, and a
// missing program fails with the error of Verify, which names it.
func TestVerifyProgramsFailed(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newCountedPrograms(t, dir)
	other := errors.New("another release")
	p.err = other
	var v verifier
	for range 2 {
		_, err := v.verify(p, "")
		require.ErrorIs(t, err, other)
	}
	assert.Equal(t, 2, p.calls)

	p.err = nil
	_, err := v.verify(p, "")
	require.NoError(t, err)
	_, err = v.verify(p, "")
	require.NoError(t, err)
	assert.Equal(t, 3, p.calls)

	require.NoError(t, os.Remove(filepath.Join(dir, "helper")))
	missing := errors.New("helper is missing")
	p.err = missing
	_, err = v.verify(p, "")
	require.ErrorIs(t, err, missing)
}

// TestVerifyProgramsChangedDuring checks that a check during which a
// program changed fails and keeps no stamp: a link that led to other
// programs before the check, and leads there again after it, is read again.
func TestVerifyProgramsChangedDuring(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	p := newCountedPrograms(t, dir)
	link := filepath.Join(dir, "initrd")
	retarget := func(target string) {
		require.NoError(t, os.Remove(link))
		require.NoError(t, os.Symlink(target, link))
	}
	p.during = func() { retarget("initrd-2") }
	var v verifier
	_, err := v.verify(p, "")
	require.ErrorIs(t, err, errProgramsChanged)

	p.during = nil
	retarget("initrd-1")
	_, err = v.verify(p, "")
	require.NoError(t, err)
	assert.Equal(t, 2, p.calls, "the programs of before the failed check are read again")
}
