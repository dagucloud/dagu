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
	// The .git file names a repository in the working directory, as with a
	// bare repository in .bare.
	t.Run("RepositoryInWorkingDirectory", func(t *testing.T) {
		dir := realDir(t)
		writeFile(t, filepath.Join(dir, ".git"), "gitdir: ./.bare\n")
		require.NoError(t, os.Mkdir(filepath.Join(dir, ".bare"), 0o750))

		got, err := worktreeRepository(folders, dir)
		require.NoError(t, err)
		assert.Empty(t, got)
	})
}

// A .git file that a program of a sandbox wrote shares no folder that the
// repository it names does not confirm, and the error says why.
func TestWorktreeRepositoryRefuses(t *testing.T) {
	folders := sandbox.NewFolders(realDir(t))
	// The list knows a folder by its inode, which a file system can give to a
	// new folder once the first is gone. So each folder stays until the last
	// case ends.
	newDir := func() string { return realDir(t) }
	// shop is a repository with the worktree fix, which a sandbox wrote.
	shop := func(t *testing.T) (repo, wt string) {
		t.Helper()
		root := newDir()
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
		home := newDir()
		writeFile(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(home, "worktrees", "x")+"\n")

		refused(t, wt, filepath.Join(home, "worktrees")+": no such file or directory")
	})
	t.Run("Submodule", func(t *testing.T) {
		_, wt := shop(t)
		writeFile(t, filepath.Join(wt, ".git"), "gitdir: ../shop/.git/modules/fix\n")

		refused(t, wt, "which is not the folder of a linked worktree in a repository")
	})
	// The worktree names the folder of another worktree of the repository.
	t.Run("OtherWorktree", func(t *testing.T) {
		repo, wt := shop(t)
		other := filepath.Join(filepath.Dir(wt), "other")
		linkWorktree(t, repo, other, "other", filepath.Join(repo, "worktrees", "other"), filepath.Join(other, ".git"))
		writeFile(t, filepath.Join(wt, ".git"), "gitdir: "+filepath.Join(repo, "worktrees", "other")+"\n")

		refused(t, wt, "names "+filepath.Join(other, ".git")+", not "+filepath.Join(wt, ".git"))
	})
	// The working directory holds a worktree of a repository elsewhere, and
	// its .git file is a hard link of the .git file of that worktree.
	t.Run("HardLink", func(t *testing.T) {
		root := newDir()
		repo, dir := filepath.Join(root, "lib", ".git"), filepath.Join(root, "work")
		nested := filepath.Join(dir, "lib")
		linkWorktree(t, repo, nested, "lib", filepath.Join(repo, "worktrees", "lib"), filepath.Join(nested, ".git"))
		shareFolder(t, folders, dir)
		require.NoError(t, os.Link(filepath.Join(nested, ".git"), filepath.Join(dir, ".git")))

		refused(t, dir, "names "+filepath.Join(nested, ".git")+", not "+filepath.Join(dir, ".git"))
	})
	// The gitdir file of the repository names the worktree in its first
	// line, and another file in its second. Git takes both lines for one
	// path, which no worktree has.
	t.Run("TwoPaths", func(t *testing.T) {
		repo, wt := shop(t)
		gitdir := filepath.Join(repo, "worktrees", "fix", "gitdir")
		writeFile(t, gitdir, filepath.Join(wt, ".git")+"\n/etc/passwd\n")

		refused(t, wt, gitdir+" names a path with a control character")
	})
	// A path with a newline would also end a line of the step's log.
	t.Run("PathWithNewline", func(t *testing.T) {
		repo, wt := shop(t)
		admin := filepath.Join(repo, "worktrees", "fix")
		writeFile(t, filepath.Join(wt, ".git"), "gitdir: "+admin+"\nThe sandbox also sees "+admin+"\n")

		refused(t, wt, filepath.Join(wt, ".git")+" names a path with a control character")
	})
	// The working directory is a folder worktrees/<id> of a folder of the
	// host, home. A sandbox that got it can write both files, which must
	// not give it home.
	t.Run("GitdirWrittenBySandbox", func(t *testing.T) {
		home := newDir()
		wt := filepath.Join(home, "worktrees", "x")
		linkWorktree(t, home, wt, "x", wt, filepath.Join(wt, ".git"))
		shareFolder(t, folders, wt)

		refused(t, wt, "a sandbox can have written "+filepath.Join(wt, "gitdir")+" in "+wt+", a folder that Dagu shared with it, which does not hold "+home)
	})
	// The gitdir file is a link of the host to a file in a folder that a
	// sandbox got, and that sandbox can have written.
	t.Run("GitdirLinkToSharedFolder", func(t *testing.T) {
		repo, wt := shop(t)
		gitdir := filepath.Join(repo, "worktrees", "fix", "gitdir")
		forged := filepath.Join(wt, "gitdir")
		writeFile(t, forged, filepath.Join(wt, ".git")+"\n")
		require.NoError(t, os.Remove(gitdir))
		require.NoError(t, os.Symlink(forged, gitdir))

		refused(t, wt, "a sandbox can have written "+gitdir+" in "+wt+", a folder that Dagu shared with it, which does not hold "+repo)
	})
	t.Run("LinkInSharedFolder", func(t *testing.T) {
		repo, wt := shop(t)
		shareFolder(t, folders, repo)
		admin := filepath.Join(repo, "worktrees", "fix")
		elsewhere := filepath.Join(newDir(), "fix")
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

// A gitdir file in a folder that Dagu shared counts when each such folder
// that holds it holds the repository too, so that a sandbox that can have
// written it had the repository already. A sandbox that got only a folder
// below the repository gains nothing by writing both files there, also
// when another sandbox had the repository.
func TestWorktreeRepositoryShared(t *testing.T) {
	for _, tc := range []struct {
		name string
		// repo, wt, and admin are below a new folder: the .git file of the
		// worktree wt names admin, the folder of its id in repo. shared are
		// the folders that sandboxes got, in order.
		repo, wt, admin string
		shared          []string
		// want is in the error, or "" for a repository that counts.
		want string
	}{
		{
			name: "RepositoryShared", repo: "shop/.git", wt: "fix", admin: "shop/.git/worktrees/fix",
			shared: []string{"shop/.git", "fix"},
		},
		{
			name: "MainWorktreeShared", repo: "shop/.git", wt: "shop.worktrees/fix", admin: "shop/.git/worktrees/fix",
			shared: []string{"shop", "shop.worktrees/fix"},
		},
		// One sandbox got shop, and another one only shop/worktrees/fix, as
		// git.worktree.add with that path makes, where it wrote both files.
		{
			name: "WorktreeBelowRepository", repo: "shop", wt: "shop/worktrees/fix", admin: "shop/worktrees/fix",
			shared: []string{"shop", "shop/worktrees/fix"},
			want:   "a folder that Dagu shared with it, which does not hold",
		},
		{
			name: "WorktreeBelowToolFolder", repo: "shop/.claude", wt: "shop/.claude/worktrees/x", admin: "shop/.claude/worktrees/x",
			shared: []string{"shop", "shop/.claude/worktrees/x"},
			want:   "a folder that Dagu shared with it, which does not hold",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			folders := sandbox.NewFolders(realDir(t))
			root := realDir(t)
			repo, wt, admin := filepath.Join(root, tc.repo), filepath.Join(root, tc.wt), filepath.Join(root, tc.admin)
			linkWorktree(t, repo, wt, filepath.Base(admin), admin, filepath.Join(wt, ".git"))
			for _, dir := range tc.shared {
				shareFolder(t, folders, filepath.Join(root, dir))
			}

			got, err := worktreeRepository(folders, wt)
			if tc.want != "" {
				require.ErrorContains(t, err, tc.want)
				assert.Empty(t, got)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, repo, got)
		})
	}
}

// unsetGitConfigVariables unsets, for the test, the variables by which git
// finds its configuration.
func unsetGitConfigVariables(t *testing.T) {
	t.Helper()
	for _, variable := range gitConfigVariables {
		t.Setenv(variable, "")
		require.NoError(t, os.Unsetenv(variable))
	}
}

// gitEnv points git at a global and a system configuration of the test
// alone, and returns their paths.
func gitEnv(t *testing.T) (global, system string) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	unsetGitConfigVariables(t)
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
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...) //nolint:gosec // a repository of the test
		// No variable of the test process, such as GIT_DIR in a hook that
		// runs the test, leads git to another repository.
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1"}
		require.NoError(t, cmd.Run())
	}
	t.Chdir(repo)
	t.Setenv("GIT_DIR", filepath.Join(repo, ".git"))

	name, email, err := hostGitIdentity(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "Global", name)
	assert.Equal(t, "system@example.com", email)
}

// Git gets no variable of Dagu but those that locate its configuration,
// also when Dagu has none of those.
func TestHostGitIdentityVariables(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}
	unsetGitConfigVariables(t)
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "user.name")
	t.Setenv("GIT_CONFIG_VALUE_0", "Injected")

	name, _, err := hostGitIdentity(context.Background())
	require.NoError(t, err)
	assert.NotEqual(t, "Injected", name)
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

// gitConfigList returns the keys and values of the configuration of git
// text, as git lists them, whatever configuration git has.
func gitConfigList(t *testing.T, text string) string {
	t.Helper()
	file := filepath.Join(realDir(t), "gitconfig")
	writeFile(t, file, text)
	cmd := exec.Command("git", "config", "--file", file, "--null", "--list") //nolint:gosec // the file of the test
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	out, err := cmd.Output()
	require.NoError(t, err)
	return string(out)
}

// A command gets the values of the host, each with every character, and no
// other key. Without values, or when git cannot read them, it gets none,
// and the log says why.
func TestGitConfig(t *testing.T) {
	global, _ := gitEnv(t)
	config := func(t *testing.T) (string, string) {
		t.Helper()
		var log bytes.Buffer
		text := gitConfig(context.Background(), &log)
		require.True(t, strings.HasPrefix(text, gitConfigHeader), text)
		return gitConfigList(t, text), log.String()
	}

	const (
		name  = "Ann \"Q\" \\ O'Neil ; # [core]\n\thooksPath = /tmp/x"
		email = "ann@example.com\"\n[include]\npath=/root/.ssh/config"
	)
	writeFile(t, global, "[user]\n\tname = "+gitQuote(name)+"\n\temail = "+gitQuote(email)+"\n")
	list, log := config(t)
	assert.Equal(t, "user.name\n"+name+"\x00user.email\n"+email+"\x00", list)
	assert.Empty(t, log)

	writeFile(t, global, "[user]\n\temail = ann@example.com\n")
	list, _ = config(t)
	assert.Equal(t, "user.email\nann@example.com\x00", list)

	writeFile(t, global, "")
	list, log = config(t)
	assert.Empty(t, list)
	assert.Empty(t, log)

	writeFile(t, global, "[user\n")
	list, log = config(t)
	assert.Empty(t, list)
	assert.Contains(t, log, "Commits in the sandbox lack the name and email address of git on this host: ")
}
