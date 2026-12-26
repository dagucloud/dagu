// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package sandboxstep

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/sys/unix"

	"github.com/dagucloud/dagu/v2/internal/sandbox"
	"github.com/dagucloud/dagu/v2/internal/sandbox/owner"
)

// realDir returns a new folder with no symbolic link in its path, as /tmp
// is one on macOS.
func realDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	return dir
}

func writeFile(t *testing.T, path, text string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
}

// linkWorktree makes the files by which git links the worktree wt to the
// repository repo under the name id, with the paths that the files hold.
func linkWorktree(t *testing.T, repo, wt, id, gitFile, gitdirFile string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(wt, 0o750))
	writeFile(t, filepath.Join(wt, ".git"), "gitdir: "+gitFile+"\n")
	writeFile(t, filepath.Join(repo, "worktrees", id, "gitdir"), gitdirFile+"\n")
	writeFile(t, filepath.Join(repo, "worktrees", id, "commondir"), "../..\n")
}

// shareFolder adds dir to folders, as a sandbox that got it does.
func shareFolder(t *testing.T, folders sandbox.Folders, dir string) {
	t.Helper()
	file, err := folders.Share(dir)
	require.NoError(t, err)
	require.NoError(t, file.Close())
}

// The repository of a linked worktree is shared when it lists the
// worktree, with absolute or relative paths, and also through links of the
// host on either side. A working directory that holds its repository, or
// none, shares nothing more and says nothing.
func TestWorktreeRepository(t *testing.T) {
	folders := sandbox.NewFolders(realDir(t))
	t.Run("Absolute", func(t *testing.T) {
		root := realDir(t)
		repo, wt := filepath.Join(root, "shop", ".git"), filepath.Join(root, "shop.worktrees", "fix")
		linkWorktree(t, repo, wt, "fix", filepath.Join(repo, "worktrees", "fix"), filepath.Join(wt, ".git"))

		got, err := worktreeRepository(folders, wt)
		require.NoError(t, err)
		assert.Equal(t, repo, got)
	})
	// As git writes them with worktree.useRelativePaths.
	t.Run("Relative", func(t *testing.T) {
		root := realDir(t)
		repo, wt := filepath.Join(root, "shop", ".git"), filepath.Join(root, "fix")
		linkWorktree(t, repo, wt, "fix", "../shop/.git/worktrees/fix", "../../../../fix/.git")

		got, err := worktreeRepository(folders, wt)
		require.NoError(t, err)
		assert.Equal(t, repo, got)
	})
	// The working directory is written through a link of the host, as /tmp
	// on macOS, and the repository names it with the link resolved. The
	// repository is shared at the path that the .git file names.
	t.Run("LinksOfHost", func(t *testing.T) {
		root, links := realDir(t), realDir(t)
		repo, wt := filepath.Join(root, "shop", ".git"), filepath.Join(root, "fix")
		require.NoError(t, os.Symlink(root, filepath.Join(links, "src")))
		linked := filepath.Join(links, "src", "shop", ".git", "worktrees", "fix")
		linkWorktree(t, repo, wt, "fix", linked, filepath.Join(wt, ".git"))

		got, err := worktreeRepository(folders, filepath.Join(links, "src", "fix"))
		require.NoError(t, err)
		assert.Equal(t, filepath.Join(links, "src", "shop", ".git"), got)
	})
	t.Run("NoRepository", func(t *testing.T) {
		got, err := worktreeRepository(folders, realDir(t))
		require.NoError(t, err)
		assert.Empty(t, got)
	})
	t.Run("MainWorktree", func(t *testing.T) {
		dir := realDir(t)
		require.NoError(t, os.Mkdir(filepath.Join(dir, ".git"), 0o750))

		got, err := worktreeRepository(folders, dir)
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

// A .git file that a program of a sandbox wrote shares no folder that the
// repository it names does not confirm, and the error says why.
func TestWorktreeRepositoryRefuses(t *testing.T) {
	folders := sandbox.NewFolders(realDir(t))
	// shop is a repository with the worktree fix, which a sandbox wrote.
	shop := func(t *testing.T) (repo, wt string) {
		t.Helper()
		root := realDir(t)
		repo, wt = filepath.Join(root, "shop", ".git"), filepath.Join(root, "fix")
		linkWorktree(t, repo, wt, "fix", filepath.Join(repo, "worktrees", "fix"), filepath.Join(wt, ".git"))
		shareFolder(t, folders, wt)
		return repo, wt
	}
	refused := func(t *testing.T, wt, want string) {
		t.Helper()
		got, err := worktreeRepository(folders, wt)
		require.ErrorContains(t, err, want)
		assert.Empty(t, got)
	}

	t.Run("FolderWithoutGitdir", func(t *testing.T) {
		_, wt := shop(t)
		home := realDir(t)
		writeFile(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(home, "worktrees", "x")+"\n")

		refused(t, wt, filepath.Join(home, "worktrees")+": no such file or directory")
	})
	t.Run("Submodule", func(t *testing.T) {
		_, wt := shop(t)
		writeFile(t, filepath.Join(wt, ".git"), "gitdir: ../shop/.git/modules/fix\n")

		refused(t, wt, "which is not the folder of a worktree in a repository, as for a submodule")
	})
	// The worktree names the folder of another worktree of the repository.
	t.Run("OtherWorktree", func(t *testing.T) {
		repo, wt := shop(t)
		other := filepath.Join(filepath.Dir(wt), "other")
		linkWorktree(t, repo, other, "other", filepath.Join(repo, "worktrees", "other"), filepath.Join(other, ".git"))
		writeFile(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(repo, "worktrees", "other")+"\n")

		refused(t, wt, "names "+filepath.Join(other, ".git")+", not "+filepath.Join(wt, ".git"))
	})
	// The gitdir file of the repository names the worktree in its first
	// line, and another file in its second. Git takes both lines for one
	// path, and so does Dagu.
	t.Run("TwoPaths", func(t *testing.T) {
		repo, wt := shop(t)
		writeFile(t, filepath.Join(repo, "worktrees", "fix", "gitdir"), filepath.Join(wt, ".git")+"\n/etc/passwd\n")

		refused(t, wt, ", not "+filepath.Join(wt, ".git"))
	})
	t.Run("PathWithNewline", func(t *testing.T) {
		repo, wt := shop(t)
		writeFile(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(repo, "worktrees", "fix")+"\n"+filepath.Join(repo, "worktrees", "fix")+"\n")

		refused(t, wt, filepath.Join(repo, "worktrees", "fix")+"\n: no such file or directory")
	})
	// The working directory is a folder worktrees/<id> of a folder of the
	// host, home. A sandbox that got it can write both files, which must
	// not give it home.
	t.Run("GitdirWrittenBySandbox", func(t *testing.T) {
		home := realDir(t)
		wt := filepath.Join(home, "worktrees", "x")
		linkWorktree(t, home, wt, "x", wt, filepath.Join(wt, ".git"))
		shareFolder(t, folders, wt)

		refused(t, wt, "a sandbox can have written "+filepath.Join(wt, "gitdir")+", which lies in a folder that Dagu shared with one, and "+home+" does not")
	})
	t.Run("LinkInSharedFolder", func(t *testing.T) {
		repo, wt := shop(t)
		shareFolder(t, folders, repo)
		admin := filepath.Join(repo, "worktrees", "fix")
		elsewhere := filepath.Join(realDir(t), "fix")
		require.NoError(t, os.Rename(admin, elsewhere))
		require.NoError(t, os.Symlink(elsewhere, admin))

		refused(t, wt, admin+" is a symbolic link in "+repo+", which Dagu shared with a sandbox")
	})
	t.Run("LargeFile", func(t *testing.T) {
		_, wt := shop(t)
		writeFile(t, filepath.Join(wt, ".git"), "gitdir: /"+strings.Repeat("a", maxGitFile))

		refused(t, wt, "holds more than 16384 bytes")
	})
	t.Run("NamedPipe", func(t *testing.T) {
		repo, wt := shop(t)
		gitdir := filepath.Join(repo, "worktrees", "fix", "gitdir")
		require.NoError(t, os.Remove(gitdir))
		require.NoError(t, unix.Mkfifo(gitdir, 0o600))
		refused(t, wt, gitdir+" is not a regular file")

		require.NoError(t, os.Remove(filepath.Join(wt, ".git")))
		require.NoError(t, unix.Mkfifo(filepath.Join(wt, ".git"), 0o600))
		refused(t, wt, filepath.Join(wt, ".git")+" is neither a folder nor a file")
	})
}

// A repository that a sandbox reaches already counts with a gitdir file
// that a sandbox wrote: sharing it gives the sandbox nothing new.
func TestWorktreeRepositoryShared(t *testing.T) {
	folders := sandbox.NewFolders(realDir(t))
	root := realDir(t)
	repo, wt := filepath.Join(root, "shop", ".git"), filepath.Join(root, "fix")
	linkWorktree(t, repo, wt, "fix", filepath.Join(repo, "worktrees", "fix"), filepath.Join(wt, ".git"))
	shareFolder(t, folders, repo)
	shareFolder(t, folders, wt)

	got, err := worktreeRepository(folders, wt)
	require.NoError(t, err)
	assert.Equal(t, repo, got)
}

// gitEnv points git at a global and a system configuration of the test,
// and returns their paths.
func gitEnv(t *testing.T) (global, system string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	dir := realDir(t)
	global, system = filepath.Join(dir, "global"), filepath.Join(dir, "system")
	writeFile(t, global, "")
	writeFile(t, system, "")
	t.Setenv("GIT_CONFIG_GLOBAL", global)
	t.Setenv("GIT_CONFIG_SYSTEM", system)
	return global, system
}

// The name and email address come from the configuration of the user, then
// of the system, and never from a repository, also when the working
// directory and the variables of Dagu name one.
func TestHostGitIdentity(t *testing.T) {
	global, system := gitEnv(t)
	writeFile(t, system, "[user]\n\tname = System\n\temail = system@example.com\n")
	writeFile(t, global, "[user]\n\tname = Global\n")
	repo := realDir(t)
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.name", "Repository"}, {"config", "user.email", "repository@example.com"}} {
		require.NoError(t, exec.Command("git", append([]string{"-C", repo}, args...)...).Run()) //nolint:gosec // a repository of the test
	}
	t.Chdir(repo)
	t.Setenv("GIT_DIR", filepath.Join(repo, ".git"))

	name, email, err := hostGitIdentity(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "Global", name)
	assert.Equal(t, "system@example.com", email)
}

// A host without git, or without the values, gives none. A configuration
// that git cannot read is an error.
func TestHostGitIdentityNone(t *testing.T) {
	global, _ := gitEnv(t)
	name, email, err := hostGitIdentity(context.Background())
	require.NoError(t, err)
	assert.Empty(t, name+email)

	writeFile(t, global, "[user\n")
	_, _, err = hostGitIdentity(context.Background())
	require.ErrorContains(t, err, global)

	t.Setenv("PATH", realDir(t))
	name, email, err = hostGitIdentity(context.Background())
	require.NoError(t, err)
	assert.Empty(t, name+email)
}

// A value of the host keeps each of its characters, and none of them adds a
// key to the configuration that git reads in the sandbox.
func TestWriteGitConfig(t *testing.T) {
	gitEnv(t)
	const (
		name  = "Ann \"Q\" \\ O'Neil ; # [core]\n\thooksPath = /tmp/x"
		email = "ann@example.com\"\n[include]\npath=/root/.ssh/config"
	)
	file := filepath.Join(realDir(t), gitConfigFile)
	require.NoError(t, writeGitConfig(file, name, email))

	out, err := exec.Command("git", "config", "--file", file, "--null", "--list").Output() //nolint:gosec // the file of the test
	require.NoError(t, err)
	assert.Equal(t, "user.name\n"+name+"\x00user.email\n"+email+"\x00include.path\n"+imageGitConfig+"\x00", string(out))
	info, err := os.Stat(file)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(gitConfigFileMode), info.Mode().Perm())
}

// The commands of a step get the name and email address of git on the host
// in a configuration that they see read-only, unless the image or the step
// sets GIT_CONFIG_SYSTEM itself. A host without them adds nothing, and one
// whose configuration git cannot read says so in the log.
func TestShareGitIdentity(t *testing.T) {
	global, _ := gitEnv(t)
	imageEnv := []string{"PATH=/usr/bin", "HOME=/root"}
	share := func(t *testing.T, imageEnv []string, vars map[string]string) ([]string, *Sandbox, string) {
		t.Helper()
		var log bytes.Buffer
		s := &Sandbox{log: &log}
		env, err := s.shareGitIdentity(context.Background(), imageEnv, vars)
		require.NoError(t, err)
		if s.gitConfigDir != "" {
			t.Cleanup(func() { _ = os.RemoveAll(s.gitConfigDir) })
		}
		return env, s, log.String()
	}

	env, s, log := share(t, imageEnv, nil)
	assert.Equal(t, imageEnv, env)
	assert.Empty(t, s.shares)
	assert.Empty(t, log)

	writeFile(t, global, "[user]\n\tname = Ann\n\temail = ann@example.com\n")
	env, s, _ = share(t, imageEnv, nil)
	file := filepath.Join(s.gitConfigDir, gitConfigFile)
	assert.Equal(t, append(imageEnv, "GIT_CONFIG_SYSTEM="+file), env)
	assert.Equal(t, []owner.Share{{Path: s.gitConfigDir, ReadOnly: true}}, s.shares)
	out, err := exec.Command("git", "config", "--file", file, "user.email").Output() //nolint:gosec // the file of the test
	require.NoError(t, err)
	assert.Equal(t, "ann@example.com\n", string(out))

	for _, tc := range []struct {
		imageEnv []string
		vars     map[string]string
	}{
		{imageEnv: imageEnv, vars: map[string]string{"GIT_CONFIG_SYSTEM": "/etc/step.gitconfig"}},
		{imageEnv: append(imageEnv, "GIT_CONFIG_SYSTEM=/opt/gitconfig")},
	} {
		env, s, _ = share(t, tc.imageEnv, tc.vars)
		assert.Equal(t, tc.imageEnv, env)
		assert.Empty(t, s.shares)
	}

	writeFile(t, global, "[user\n")
	env, s, log = share(t, imageEnv, nil)
	assert.Equal(t, imageEnv, env)
	assert.Empty(t, s.shares)
	assert.Contains(t, log, "Commits in the sandbox lack the name and email address of git on this host: ")
}
