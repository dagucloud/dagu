// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux

package sandbox

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// oneUser is the range of the one restricted user uid.
func oneUser(uid uint32) config.SandboxConfig {
	return config.SandboxConfig{Mode: config.SandboxModeUser, UID: uid, Size: 1}
}

// privateHome calls MakePrivateHome for the one restricted user uid and
// removes the private HOME at the end of the test.
func privateHome(t *testing.T, uid uint32, home string, lookup func(string) (string, bool)) *PrivateHome {
	t.Helper()
	return privateHomeIn(t, uid, "", "", home, lookup)
}

// privateHomeIn is privateHome for a process in the working directory dir of
// a run with the work directory work.
func privateHomeIn(t *testing.T, uid uint32, work, dir, home string, lookup func(string) (string, bool)) *PrivateHome {
	t.Helper()
	private, err := MakePrivateHome(oneUser(uid), work, dir, home, lookup)
	require.NoError(t, err)
	if private != nil {
		t.Cleanup(func() { _ = private.Remove() })
	}
	return private
}

// A HOME that the restricted user can write, such as /tmp, would give a later
// step the git config, the hooks or the .pth files that an agent planted.
// Each call makes a new private HOME, which its function removes. It needs no
// root.
func TestMakePrivateHome(t *testing.T) {
	t.Parallel()
	none := func(string) (string, bool) { return "", false }

	shared := t.TempDir()
	require.NoError(t, os.Chmod(shared, os.ModeSticky|0o777)) //nolint:gosec // a folder that any user can write, as /tmp
	created, err := MakePrivateHome(oneUser(testUID), "", "", shared, none)
	require.NoError(t, err)
	require.NotNil(t, created)
	assert.Contains(t, created.Reason, "the restricted user can write or replace "+shared)
	private := created.Env["HOME"]
	assert.NotEqual(t, shared, private)
	info, err := os.Stat(private)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o700), info.Mode().Perm())
	assert.False(t, writableBy(private, idRange{first: testUID, size: 1}))
	assert.Equal(t, filepath.Join(private, ".config"), created.Env["XDG_CONFIG_HOME"])
	assert.NotEqual(t, private, privateHome(t, testUID, shared, none).Env["HOME"], "each step gets its own HOME")
	require.NoError(t, created.Remove())
	assert.NoDirExists(t, private)

	safe := t.TempDir()
	require.NoError(t, os.Chmod(safe, 0o700))
	assert.Nil(t, privateHome(t, testUID, safe, none), "a HOME of the worker stays")

	xdg := func(name string) (string, bool) { return shared, name == "XDG_CONFIG_HOME" }
	assert.NotNil(t, privateHome(t, testUID, safe, xdg), "a config folder that the restricted user can write is replaced")

	assert.NotNil(t, privateHome(t, testUID, filepath.Join(shared, "missing"), none), "a HOME that does not exist could be made by the restricted user")
	assert.Nil(t, privateHome(t, testUID, filepath.Join(safe, "missing"), none), "a HOME that only the worker could make stays")

	inSticky := filepath.Join(shared, "home")
	require.NoError(t, os.Mkdir(inSticky, 0o700))
	assert.Nil(t, privateHome(t, testUID, inSticky, none), "a sticky folder keeps the restricted user from renaming the HOME")
	assert.NotNil(t, privateHome(t, testUID, shared+"/missing/../home", none), "the restricted user could make the folder that a .. leaves as a link")

	open := t.TempDir()
	require.NoError(t, os.Chmod(open, 0o777)) //nolint:gosec // a folder that any user can write, without the sticky bit
	inOpen := filepath.Join(open, "home")
	require.NoError(t, os.Mkdir(inOpen, 0o700))
	assert.NotNil(t, privateHome(t, testUID, inOpen, none), "a HOME that the restricted user can rename is replaced")
	assert.NotNil(t, privateHomeIn(t, testUID, "", open, "home", none), "a relative HOME counts from the working directory of the process")

	// The target holds every XDG folder, so that only the link is unsafe.
	target := t.TempDir()
	for _, folder := range homeFolders {
		require.NoError(t, os.MkdirAll(filepath.Join(target, folder.dir), 0o700))
	}
	link := filepath.Join(open, "link")
	require.NoError(t, os.Symlink(target, link))
	assert.NotNil(t, privateHome(t, testUID, link, none), "a link to a safe HOME that the restricted user can replace is replaced")
	start := filepath.Join(safe, "start")
	require.NoError(t, os.Symlink(link, start))
	assert.NotNil(t, privateHome(t, testUID, start, none), "a safe link that leads through a link that the restricted user can replace is replaced")
	require.NoError(t, os.Mkdir(filepath.Join(open, "dir"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(open, "dir"), filepath.Join(safe, "up")))
	assert.NotNil(t, privateHome(t, testUID, filepath.Join(safe, "up")+"/../home", none), "a .. after a link leads to the folder the restricted user can rename")

	xdgHome := filepath.Join(t.TempDir(), "home")
	require.NoError(t, os.MkdirAll(filepath.Join(xdgHome, ".config"), 0o700))
	require.NoError(t, os.Chmod(filepath.Join(xdgHome, ".config"), 0o777)) //nolint:gosec // a config folder that any user can write
	assert.NotNil(t, privateHome(t, testUID, xdgHome, none), "a default config folder that the restricted user can write is replaced")
	relative := func(name string) (string, bool) { return "config", name == "XDG_CONFIG_HOME" }
	assert.NotNil(t, privateHomeIn(t, testUID, "", safe, xdgHome, relative), "a program that ignores a relative XDG value reads the default config folder")

	// The owner of a folder can give itself write access. The test process
	// stands in for the restricted user, so this needs no root either.
	owned := t.TempDir()
	require.NoError(t, os.Chmod(owned, 0o500))
	assert.True(t, writableBy(owned, idRange{first: uint32(os.Getuid()), size: 1}), "a folder of the restricted user counts as writable whatever its mode") // #nosec G115 -- a user ID is not negative.
}

// A relative working directory counts from the folder of the worker, and the
// default config folder below a relative HOME counts from it once. It changes
// the folder of the process, so it does not run in parallel.
func TestMakePrivateHomeRelativeWorkingDir(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.MkdirAll(filepath.Join("work", "home", ".config"), 0o700))
	require.NoError(t, os.Chmod(filepath.Join("work", "home", ".config"), 0o777)) //nolint:gosec // a config folder that any user can write
	assert.NotNil(t, privateHomeIn(t, testUID, "", "work", "home", func(string) (string, bool) { return "", false }))
}

// The restricted user owns the work directory of the run during a sandboxed
// agent step, and the restore keeps what it wrote there, such as a .gitconfig.
// So a HOME or an XDG folder in it is replaced, also one of the worker with the
// mode 0755, and so is a link that leads into it. It needs no root.
func TestMakePrivateHomeInTheWorkDir(t *testing.T) {
	t.Parallel()
	none := func(string) (string, bool) { return "", false }
	work := t.TempDir()
	home := filepath.Join(work, "home")
	require.NoError(t, os.Mkdir(home, 0o755))
	safe := t.TempDir()
	require.NoError(t, os.Chmod(safe, 0o700))
	link := filepath.Join(safe, "link")
	require.NoError(t, os.Symlink(home, link))
	assert.Nil(t, privateHomeIn(t, testUID, work, "", safe, none), "a HOME outside the work directory stays")

	inWork := privateHomeIn(t, testUID, work, "", home, none)
	require.NotNil(t, inWork, "a HOME in the work directory is replaced")
	assert.Equal(t, home+" is in the work directory of the run", inWork.Reason)
	assert.NotNil(t, privateHomeIn(t, testUID, work, "", link, none), "a link into the work directory is replaced")
	assert.NotNil(t, privateHomeIn(t, testUID, work, work, "home", none), "a relative HOME counts from the working directory")
	xdg := func(name string) (string, bool) { return home, name == "XDG_CACHE_HOME" }
	assert.NotNil(t, privateHomeIn(t, testUID, work, "", safe, xdg), "an XDG folder in the work directory is replaced")
}

// A private HOME in a temp folder that the restricted user could rename fails
// the step instead.
func TestMakePrivateHomeNeedsASafeTempFolder(t *testing.T) {
	open := t.TempDir()
	require.NoError(t, os.Chmod(open, 0o777)) //nolint:gosec // a folder that any user can write, without the sticky bit
	t.Setenv("TMPDIR", open)
	private, err := MakePrivateHome(oneUser(testUID), "", "", "", func(string) (string, bool) { return "", false })
	require.ErrorContains(t, err, "the restricted user can replace the private HOME")
	assert.Nil(t, private)
	names, err := os.ReadDir(open)
	require.NoError(t, err)
	assert.Empty(t, names, "the private HOME is removed")
}

// The private HOME and the XDG folders below it name the folder that Dagu
// made, also when TMPDIR is relative or has a ".." after a link, so the
// removal of the HOME removes them. It changes the folder of the process, so
// it does not run in parallel.
func TestMakePrivateHomeResolvesTheTempFolder(t *testing.T) {
	base := t.TempDir()
	t.Chdir(base)
	require.NoError(t, os.MkdirAll(filepath.Join("other", "nested"), 0o700))
	require.NoError(t, os.Mkdir(filepath.Join("other", "tmp"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(base, "other", "nested"), "link"))
	shared := t.TempDir()
	require.NoError(t, os.Chmod(shared, os.ModeSticky|0o777)) //nolint:gosec // a folder that any user can write, as /tmp
	none := func(string) (string, bool) { return "", false }

	for _, tmp := range []string{filepath.Join(base, "link") + "/../tmp", filepath.Join("other", "tmp")} {
		t.Setenv("TMPDIR", tmp)
		private, err := MakePrivateHome(oneUser(testUID), "", "", shared, none)
		require.NoError(t, err, tmp)
		assert.True(t, filepath.IsAbs(private.Env["HOME"]), tmp)
		require.NoError(t, os.MkdirAll(private.Env["XDG_CONFIG_HOME"], 0o700))
		require.NoError(t, private.Remove())
		assert.NoDirExists(t, private.Env["XDG_CONFIG_HOME"], tmp)
	}
}

// An access ACL can let the restricted user write a folder whatever its mode.
// It needs no root.
func TestMakePrivateHomeACL(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	require.NoError(t, os.Chmod(home, 0o755))
	setUserACL(t, home, aclNames[0])
	assert.NotNil(t, privateHome(t, testUID, home, func(string) (string, bool) { return "", false }))
}

// A link of the restricted user in a sticky folder can be replaced by it,
// although the sticky bit keeps it from replacing an entry of the worker. The
// folder is writable by the group, not by all, so that fs.protected_symlinks
// does not already stop the link.
func TestMakePrivateHomeLinkOfTheUser(t *testing.T) {
	requireIsolation(t)
	shared := t.TempDir()
	require.NoError(t, os.Chown(shared, os.Geteuid(), testGID))
	require.NoError(t, os.Chmod(shared, os.ModeSticky|0o770))
	safe := t.TempDir()
	require.NoError(t, os.Chmod(safe, 0o700))
	link := filepath.Join(shared, "home")
	require.NoError(t, os.Symlink(safe, link))
	none := func(string) (string, bool) { return "", false }
	assert.Nil(t, privateHome(t, testUID, link, none), "a link of the worker in a sticky folder stays")

	require.NoError(t, os.Lchown(link, testUID, testGID))
	assert.NotNil(t, privateHome(t, testUID, link, none))
}

// The check covers every restricted user of the range: a later step can
// follow a sandboxed agent step that ran as any of them.
func TestMakePrivateHomeCoversTheRange(t *testing.T) {
	requireIsolation(t)
	home := t.TempDir()
	require.NoError(t, os.Chown(home, testUID+5, testGID+5))
	none := func(string) (string, bool) { return "", false }

	cfg := config.SandboxConfig{Mode: config.SandboxModeUser, UID: testUID, Size: 8}
	private, err := MakePrivateHome(cfg, "", "", home, none)
	require.NoError(t, err)
	require.NotNil(t, private, "a HOME of the sixth restricted user")
	require.NoError(t, private.Remove())

	cfg.Size = 5
	private, err = MakePrivateHome(cfg, "", "", home, none)
	require.NoError(t, err)
	assert.Nil(t, private, "a HOME of a user outside the range")
}
