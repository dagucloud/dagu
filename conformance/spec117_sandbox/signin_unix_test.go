// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build linux || darwin

package spec117_sandbox_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// claudeSignInStub is a CLI of the provider claude that shows the
// credential of its sign-in where Claude Code finds it, and writes the
// folder of it to sign-in-dir. With a key or a token it needs none, and
// without any it fails as Claude Code does.
const claudeSignInStub = `#!/bin/sh
cat > /dev/null
store=$CLAUDE_SECURESTORAGE_CONFIG_DIR
if [ -n "$store" ] && [ -f "$store/.credentials.json" ]; then
	echo "$store" > sign-in-dir
	cat "$store/.credentials.json"
elif [ -n "$ANTHROPIC_API_KEY" ]; then
	echo "a key"
elif [ -n "$CLAUDE_CODE_OAUTH_TOKEN" ]; then
	echo "a token"
else
	echo "Not logged in · Please run /login"
	exit 1
fi
`

// codexSignInStub is a CLI of the provider codex that shows the credential
// of its sign-in where Codex finds it.
const codexSignInStub = `#!/bin/sh
cat > /dev/null
cat "${CODEX_HOME:-$HOME/.codex}/auth.json"
`

// Once a person signed claude and codex in, agent steps without a key get
// the credential: claude in a named sandbox and in one of its run, in the
// folder that its variable names, and codex through a link in its own
// folder. A step with the key or a token of claude gets none. Once the agents ended,
// a run step and a shell of the named sandbox find neither the folder nor
// the link. A credential that a person made in a named sandbox stays, and
// codex uses it. dagu sandbox sign-in lists the sign-ins, and a sign-out
// deletes the folder of one.
func TestSandboxSignIn(t *testing.T) {
	t.Parallel()

	h := newSandboxHost(t)
	h.dagu.WriteExecutable("stubs/claude", claudeSignInStub)
	h.dagu.WriteExecutable("stubs/codex", codexSignInStub)
	signIn(t, h.dataDir(), "default", "claude", ".credentials.json")
	signIn(t, h.dataDir(), "default", "codex", "auth.json")

	steps := h.run(t, 0, "run_sign_in.yaml", "STUBS="+h.dagu.ProjectPath("stubs"))
	for name, want := range map[string]string{
		"claude_named":   "claude of the namespace\n",
		"claude_unnamed": "claude of the namespace\n",
		"claude_keyed":   "a key\n",
		"claude_token":   "a token\n",
		"codex_named":    "codex of the namespace\n",
		"left":           "no folder\nno link\n",
		"codex_own":      "codex of the sandbox\n",
	} {
		require.Equal(t, "succeeded", steps[name].Status, "%s: %s", name, steps[name].Error)
		require.Contains(t, steps[name].Stdout, want, name)
	}
	h.dagu.RunWithEnv(h.env, "sandbox", "shell", "own", "--", "cat", "/root/.codex/auth.json").ExpectStdout("codex of the sandbox\n")

	list := h.dagu.RunWithEnv(h.env, "sandbox", "sign-in")
	list.ExpectExitCode(0)
	list.ExpectStdout("CLI     SIGNED IN\nclaude  yes\ncodex   yes\n")
	data, err := os.ReadFile(h.dagu.ProjectPath("sign-in-dir"))
	require.NoError(t, err)
	dir := strings.TrimSpace(string(data))
	h.dagu.RunWithEnv(h.env, "sandbox", "shell", "sign-in", "--", "test", "-e", dir).ExpectExitCode(1)

	signOut := h.dagu.RunWithEnv(h.env, "sandbox", "sign-out", "claude")
	signOut.ExpectExitCode(0)
	signOut.ExpectStdout("Signed claude out.\n")
	require.NoDirExists(t, dir)
}

// signIn writes the credential of the agent CLI cli, its file name, where
// Dagu keeps the sign-in of cli for the namespace whose folder is ns on the
// host whose data directory is data, as a sign-in of a person does. The
// sign-in itself needs an account of the vendor.
func signIn(t *testing.T, data, ns, cli, name string) {
	t.Helper()
	dir := filepath.Join(data, "sandboxes", "sign-ins", ns, cli)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(cli+" of the namespace\n"), 0o600))
}

// requireNoRunSandbox waits until the host of h holds no sandbox of a run,
// such as that of a sign-in, which Dagu deletes once its CLI ended.
func (h sandboxHost) requireNoRunSandbox(t *testing.T) {
	t.Helper()
	runs := filepath.Join(h.dataDir(), "sandboxes", "runs")
	require.Eventually(t, func() bool {
		left, err := os.ReadDir(runs)
		return err == nil && len(left) == 0
	}, ownerWait, 100*time.Millisecond, "a sandbox of a run is left on the host")
}
