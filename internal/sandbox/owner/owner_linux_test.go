// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package owner_test

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestOwnerDir checks that the owner, which outlives the process of the
// step that started it, does not hold the working directory of that
// process.
func TestOwnerDir(t *testing.T) {
	requireHost(t)
	t.Chdir(t.TempDir())
	sb := open(t, named("owner-dir"))
	defer func() { _ = sb.Close() }()
	owned := owners(namedDir("owner-dir"))
	require.Len(t, owned, 1)
	cwd, err := os.Readlink("/proc/" + strconv.Itoa(owned[0]) + "/cwd")
	require.NoError(t, err)
	assert.Equal(t, "/", cwd)
}

// TestUnremovedSave checks that a save is no failed save when Dagu cannot
// remove the save before it: the next step hears of no lost files.
func TestUnremovedSave(t *testing.T) {
	requireHost(t)
	group := otherGroup(t)
	req := named("unremoved")
	dir := namedDir("unremoved")
	sb := open(t, req)
	mustSh(t, sb, "echo first > /root/file")
	closeAndSave(t, sb, dir)

	// The owner is root in a user namespace that maps only the user and the
	// group of Dagu, so it cannot write in a folder of another group.
	old, err := filepath.EvalSymlinks(filepath.Join(dir, "sandbox", "saved"))
	require.NoError(t, err)
	require.NoError(t, os.Chown(old, -1, group))
	require.NoError(t, os.Chmod(old, 0o500))
	t.Cleanup(func() { _ = os.Chmod(old, 0o700) })
	sb = open(t, req)
	mustSh(t, sb, "echo second > /root/file")
	require.NoError(t, sb.Close())
	eventually(t, testIdle+time.Minute, func() bool { return len(owners(dir)) == 0 },
		"the owner of an idle sandbox ended")

	// Let the next start remove the old save.
	require.NoError(t, os.Chmod(old, 0o700))
	var log syncBuffer
	req.Log = &log
	sb = open(t, req)
	defer func() { _ = sb.Close() }()
	assert.NotContains(t, log.String(), "could not save")
	assert.Equal(t, "second", mustSh(t, sb, "cat /root/file"))
}

// otherGroup returns a group of this process other than its primary group,
// or skips the test without one; docker run adds one with --group-add.
func otherGroup(t *testing.T) int {
	t.Helper()
	groups, err := os.Getgroups()
	require.NoError(t, err)
	for _, g := range groups {
		if g != os.Getgid() {
			return g
		}
	}
	t.Skip("the test needs a supplementary group")
	return 0
}
