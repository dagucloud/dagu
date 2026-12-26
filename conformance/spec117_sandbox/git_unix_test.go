// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Git works in a sandbox as on the host. Commits have the name and email
// address of git on the host, below the system configuration and the
// configuration of the repository, git config --system works as without
// them, and a step whose GIT_CONFIG_SYSTEM names another file gets none.
// The setup of the sandbox has them too.
// Two agents commit at once in the worktrees that git.worktree.add made,
// whose repository the sandbox also sees, and the log says so. A .git file
// that names a folder of the host, and a gitdir file that a sandbox could
// write, share nothing, and the log says why. So does the log when Dagu
// does not change an /etc/gitconfig that is a symbolic link.
func TestSandboxGit(t *testing.T) {
	t.Parallel()

	global := filepath.Join(t.TempDir(), "gitconfig")
	require.NoError(t, os.WriteFile(global, []byte("[user]\n\tname = Host Person\n\temail = host@example.com\n"), 0o600))
	h := newSandboxHost(t, "GIT_CONFIG_GLOBAL="+global)
	// git runs git on the host with the configuration of the test alone, so
	// that none of the person who runs it, such as commit.gpgsign, nor a
	// GIT_DIR of a hook that runs the test, applies.
	git := func(args ...string) string {
		cmd := exec.Command("git", args...) //nolint:gosec // a repository of the test
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_GLOBAL=" + global, "GIT_CONFIG_NOSYSTEM=1"}
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		require.NoError(t, err, stderr.String())
		return string(out)
	}
	shop := h.dagu.ProjectPath("shop")
	git("init", "-q", shop)
	git("-C", shop, "-c", "user.name=Base", "-c", "user.email=base@example.com", "commit", "-q", "--allow-empty", "-m", "base")
	h.dagu.Mkdir("plain")
	secret := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(secret, "token"), []byte("token\n"), 0o600))
	folder := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(folder, "worktrees", "x"), 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(folder, "secret.txt"), []byte("secret\n"), 0o600))

	steps := h.run(t, 0, "run_git.yaml", "SECRET="+secret, "FOLDER="+folder)

	require.Equal(t, "Host Person\n", steps["setup_identity"].Stdout, steps["setup_identity"].Stderr)
	require.Equal(t, "Host Person <host@example.com>\nSystem Person\nno system email\nSystem Person <host@example.com>\nRepository Person <host@example.com>\n",
		steps["identity"].Stdout, steps["identity"].Stderr)
	require.Equal(t, "none\n", steps["own_config"].Stdout)

	repo, err := filepath.EvalSymlinks(filepath.Join(shop, ".git"))
	require.NoError(t, err)
	for _, agent := range []string{"a", "b"} {
		s := steps["agent_"+agent]
		require.Equal(t, "succeeded", s.Status, s.Stderr)
		require.Contains(t, s.Stderr, "The sandbox also sees "+repo+", the repository of this git worktree.\n")
		var want strings.Builder
		for i := 5; i >= 1; i-- {
			fmt.Fprintf(&want, "Host Person %s %d\n", agent, i)
		}
		want.WriteString("Base base\n")
		require.Equal(t, want.String(), git("-C", shop, "log", "--format=%an %s", "agent-"+agent))
	}

	const refused = "The sandbox does not see the repository of this git worktree: "
	require.Equal(t, "not visible\n", steps["forged"].Stdout)
	require.Contains(t, steps["forged"].Stderr, refused)
	require.Equal(t, "not visible\n", steps["backlinked"].Stdout)
	require.Contains(t, steps["backlinked"].Stderr, refused+"a sandbox can have written ")

	require.Equal(t, "succeeded", steps["linked_config"].Status, steps["linked_config"].Stderr)
	require.Contains(t, steps["linked_config"].Stderr,
		"Commits in the sandbox can lack the name and email address of git on this host: /etc/gitconfig is a symbolic link\n")
}
