// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package sandboxstep

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/sandbox/client"
	"github.com/dagucloud/dagu/v2/internal/sandbox/guest"
	"github.com/dagucloud/dagu/v2/internal/sandbox/storage"
)

// A command of a CLI gets the sign-in of the namespace while there is one:
// claude the folder in its variable, and codex a link at its credential in
// the folder of codex, which the variables of the command place. A key, a
// token, another provider of the model, or a folder of the credential that
// the step itself gives wins, and those of the image or an empty one do
// not.
func TestSignIn(t *testing.T) {
	host := storage.Host{Dir: t.TempDir()}
	claude, codex := lookUpCLI(t, "claude"), lookUpCLI(t, "codex")
	box := &Sandbox{
		host:      host,
		namespace: storage.Namespace{Name: namespace.DefaultName},
		env:       []string{"HOME=/root", "CODEX_HOME=/image/codex", "ANTHROPIC_API_KEY="},
		stepEnv:   map[string]string{"ANTHROPIC_API_KEY": ""},
	}
	for _, cli := range []*agentcli.CLI{claude, codex} {
		in, err := box.SignIn(cli)
		require.NoError(t, err)
		assert.Equal(t, SignIn{}, in, "%s without a sign-in", cli.Name)
	}

	signIn := func(cli, file string) string {
		t.Helper()
		dir, err := storage.SignInDir(host, box.namespace, cli)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, file), []byte("{}"), 0o600))
		return dir
	}
	claudeDir, codexDir := signIn("claude", ".credentials.json"), signIn("codex", "auth.json")
	in, err := box.SignIn(claude)
	require.NoError(t, err)
	assert.Equal(t, SignIn{
		Env:    []string{"CLAUDE_SECURESTORAGE_CONFIG_DIR=" + claudeDir},
		Shares: []client.Share{{Path: claudeDir}},
	}, in)
	in, err = box.SignIn(codex)
	require.NoError(t, err)
	assert.Equal(t, SignIn{
		Shares: []client.Share{{Path: codexDir}},
		Links:  []guest.Link{{Path: "/image/codex/auth.json", Target: filepath.Join(codexDir, "auth.json")}},
	}, in)
	box.env = []string{"HOME=/home/node"}
	in, err = box.SignIn(codex)
	require.NoError(t, err)
	assert.Equal(t, []guest.Link{{Path: "/home/node/.codex/auth.json", Target: filepath.Join(codexDir, "auth.json")}}, in.Links)

	for cli, own := range map[*agentcli.CLI][]string{
		claude: {
			"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_PROFILE", "ANTHROPIC_FEDERATION_RULE_ID",
			"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY",
			"CLAUDE_CODE_USE_MANTLE", "CLAUDE_CODE_USE_ANTHROPIC_AWS", "CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD",
			"CLAUDE_SECURESTORAGE_CONFIG_DIR",
		},
		codex: {"CODEX_API_KEY", "CODEX_ACCESS_TOKEN", "CODEX_HOME", "HOME"},
	} {
		for _, name := range own {
			box.stepEnv = map[string]string{name: "/work/" + name}
			in, err := box.SignIn(cli)
			require.NoError(t, err)
			assert.Equal(t, SignIn{Own: name}, in)
		}
	}
	box.stepEnv = map[string]string{"CLAUDE_CONFIG_DIR": "/work/.claude"}
	in, err = box.SignIn(claude)
	require.NoError(t, err)
	assert.True(t, in.Given(), "a folder of the settings of claude")

	in, err = box.SignIn(lookUpCLI(t, "gemini"))
	require.NoError(t, err)
	assert.Equal(t, SignIn{}, in)
}

// A CLI that said that it has no sign-in and no key learns the command that
// signs it in for the namespace of the step, on the host of the worker of
// a run on one, which knows a namespace that its registry lacks by its ID.
// A CLI that got the sign-in is told to sign in again or to update itself,
// and one whose step names the folder of its credential, to sign in there.
// One whose step gave it a key, a token, or another provider is told
// nothing more. A CLI that no person signs in for a namespace is signed in
// in a named sandbox.
func TestNotSignedIn(t *testing.T) {
	ops := storage.Namespace{ID: "0b3a8e0e-6f0b-4c47-9d64-1f1f7c1a2b3c", Name: "ops"}
	given := SignIn{Shares: []client.Share{{Path: "/data/sign-ins/default/claude"}}}
	for _, tc := range []struct {
		name string
		box  *Sandbox
		cli  string
		in   SignIn
		want string
	}{
		{"NamespacesOff", &Sandbox{namespace: storage.Namespace{Name: namespace.DefaultName}}, "claude", SignIn{},
			`claude has no sign-in and no key: sign it in with "dagu sandbox sign-in claude", or give the step its API key in ANTHROPIC_API_KEY, in env or secrets`},
		{"Named", &Sandbox{host: storage.Host{Namespaces: true}, namespace: ops}, "codex", SignIn{},
			`codex has no sign-in and no key: sign it in with "dagu sandbox sign-in --namespace ops codex", or give the step its API key in CODEX_API_KEY, in env or secrets`},
		{"Worker", &Sandbox{host: storage.Host{Namespaces: true}, namespace: storage.Namespace{ID: ops.ID, Name: "ops", Remote: true}, run: runtime.Context{WorkerID: "gpu-1"}}, "claude", SignIn{},
			`claude has no sign-in and no key: sign it in with "dagu sandbox sign-in --namespace 0b3a8e0e-6f0b-4c47-9d64-1f1f7c1a2b3c claude" on the host of the worker gpu-1, or give the step its API key in ANTHROPIC_API_KEY, in env or secrets`},
		{"Given", &Sandbox{namespace: storage.Namespace{Name: namespace.DefaultName}}, "claude", given,
			`claude found no sign-in, although Dagu gave it the one of the namespace: sign it in again with "dagu sandbox sign-in claude", or update the claude of the image`},
		{"OwnFolder", &Sandbox{namespace: storage.Namespace{Name: namespace.DefaultName}}, "codex", SignIn{Own: "CODEX_HOME"},
			`codex has no sign-in in the folder that the step names in CODEX_HOME: sign it in there, or leave CODEX_HOME out of the step to use the sign-in of "dagu sandbox sign-in codex"`},
		{"OwnKey", &Sandbox{namespace: storage.Namespace{Name: namespace.DefaultName}}, "claude", SignIn{Own: "ANTHROPIC_API_KEY"}, ""},
		{"OwnToken", &Sandbox{namespace: storage.Namespace{Name: namespace.DefaultName}}, "codex", SignIn{Own: "CODEX_ACCESS_TOKEN"}, ""},
		{"OwnProvider", &Sandbox{namespace: storage.Namespace{Name: namespace.DefaultName}}, "claude", SignIn{Own: "CLAUDE_CODE_USE_BEDROCK"}, ""},
		{"NamedSandbox", &Sandbox{namespace: ops, name: "dev"}, "gemini", SignIn{},
			`gemini has no sign-in and no key in the sandbox: sign it in with "dagu sandbox shell --namespace ops dev -- gemini", or give the step its API key in GEMINI_API_KEY, in env or secrets`},
		{"SandboxOfRun", &Sandbox{namespace: storage.Namespace{Name: namespace.DefaultName}}, "gemini", SignIn{},
			`gemini has no sign-in and no key in the sandbox: give the step its API key in GEMINI_API_KEY, in env or secrets, or name the sandbox and sign gemini in with "dagu sandbox shell NAME -- gemini"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.Equal(t, tc.want, tc.box.NotSignedIn(lookUpCLI(t, tc.cli), tc.cli, tc.in))
		})
	}
}

func lookUpCLI(t *testing.T, name string) *agentcli.CLI {
	t.Helper()
	cli, ok := agentcli.Lookup(name)
	require.True(t, ok)
	return cli
}
