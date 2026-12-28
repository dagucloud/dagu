// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package api_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/sandbox"
	"github.com/dagucloud/dagu/v3/internal/sandbox/storage"
	"github.com/dagucloud/dagu/v3/internal/service/frontend"
	"github.com/dagucloud/dagu/v3/internal/test"
)

// agentDAG is a DAG whose steps run in its sandbox, with head before its
// steps, and the step review, whose attempt is with.
func agentDAG(head, with string) string {
	return head + "steps:\n  - id: review\n    action: harness.run\n    with: { prompt: Review., " + with + " }\n"
}

// signInsOf returns whether the details of the DAG of file tell that it may
// lack a sign-in, and the sign-ins that its run lacks.
func signInsOf(t *testing.T, server test.Server, file string) (bool, api.DAGSignIns) {
	t.Helper()
	var details api.GetDAGDetails200JSONResponse
	server.Client().Get("/api/v1/dags/"+file).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &details)
	var signIns api.DAGSignIns
	server.Client().Get("/api/v1/dags/"+file+"/sign-ins").ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &signIns)
	return details.SandboxSignIns, signIns
}

// A run on the host of the server names each agent CLI of its sandboxed
// steps that no connection, credential, or sign-in serves, once, with the
// first step that runs it, and tells whether a connection of that step
// alone would serve it.
func TestDAGSignIns(t *testing.T) {
	t.Parallel()
	host := newFakeSandboxHost()
	server := test.SetupServer(t, test.WithServerOptions(frontend.WithSandboxHost(host)))
	hostName, err := os.Hostname()
	require.NoError(t, err)
	dir := server.Config.Paths.DAGsDir
	writeDAG(t, dir, "agents.yaml", `sandbox: true
steps:
  - id: review
    action: harness.run
    with: { provider: claude, prompt: Review. }
  - id: again
    action: harness.run
    with: { provider: claude, prompt: Again. }
  - id: fix
    action: harness.run
    with:
      provider: claude
      connection: anthropic
      model: sonnet
      prompt: Fix.
      fallback:
        - provider: codex
  - id: test
    run: make test
`)

	needs, signIns := signInsOf(t, server, "agents")
	assert.True(t, needs)
	assert.Equal(t, api.DAGSignIns{Host: hostName, Missing: []api.MissingSignIn{
		{Cli: "claude", Step: "review", Connection: true},
		{Cli: "codex", Step: "fix", Connection: false},
	}}, signIns)

	host.mu.Lock()
	host.signedIn = map[string][]string{"default": {"claude"}}
	host.mu.Unlock()
	_, signIns = signInsOf(t, server, "agents")
	assert.Equal(t, []api.MissingSignIn{{Cli: "codex", Step: "fix"}}, signIns.Missing)
}

// A sandbox that Dagu makes from the default image of a host other than the
// built-in one can give the CLI what Dagu does not read, and one that a
// step takes as it is has its own image.
func TestDAGSignIns_HostImage(t *testing.T) {
	t.Parallel()
	host := newFakeSandboxHost(storage.Info{Namespace: storage.Namespace{Name: "default"}, Name: "made", Image: sandbox.DefaultImage})
	host.defaults.Image = "python:3.13"
	server := test.SetupServer(t, test.WithServerOptions(frontend.WithSandboxHost(host)))
	dir := server.Config.Paths.DAGsDir
	for _, tc := range []struct {
		file, head string
		missing    bool
	}{
		{file: "run", head: "sandbox: true\n"},
		{file: "new", head: "sandbox: { name: new }\n"},
		{file: "made", head: "sandbox: { name: made }\n", missing: true},
		{file: "builtin", head: "sandbox: { image: " + sandbox.DefaultImage + " }\n", missing: true},
	} {
		writeDAG(t, dir, tc.file+".yaml", agentDAG(tc.head, "provider: claude"))
		_, signIns := signInsOf(t, server, tc.file)
		assert.Equal(t, tc.missing, len(signIns.Missing) > 0, tc.file)
	}
}

// A variable that is empty, or that the CLI does not take as its
// credential, leaves the CLI on its sign-in, as at the run.
func TestDAGSignIns_NoCredential(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithServerOptions(frontend.WithSandboxHost(newFakeSandboxHost())))
	dir := server.Config.Paths.DAGsDir
	for _, tc := range []struct{ file, head, with, cli string }{
		{file: "openai", head: "sandbox: true\nenv:\n  - OPENAI_API_KEY: a-key\n", with: "provider: codex", cli: "codex"},
		{file: "settings", head: "sandbox: true\nenv:\n  - ANTHROPIC_MODEL: opus\n  - CLAUDE_CODE_MAX_OUTPUT_TOKENS: \"8000\"\n", with: "provider: claude", cli: "claude"},
		{file: "empty", head: "sandbox: true\nenv:\n  - ANTHROPIC_API_KEY: \"\"\n", with: "provider: claude", cli: "claude"},
		{file: "param", head: "sandbox: true\nparams:\n  - ANTHROPIC_API_KEY: \"\"\n", with: "provider: claude", cli: "claude"},
	} {
		writeDAG(t, dir, tc.file+".yaml", agentDAG(tc.head, tc.with))
		needs, signIns := signInsOf(t, server, tc.file)
		assert.True(t, needs, tc.file)
		assert.Equal(t, []api.MissingSignIn{{Cli: tc.cli, Step: "review", Connection: true}}, signIns.Missing, tc.file)
	}
}

// A credential of the CLI that a step may get from any source of the run,
// and a model connection, serve it without a sign-in, and Dagu says nothing
// where it cannot tell: of a sandbox of another image, whose variables and
// files it does not read, and of a .env file whose path only the run
// resolves.
func TestDAGSignIns_Served(t *testing.T) {
	t.Parallel()
	ns := storage.Namespace{Name: "default"}
	host := newFakeSandboxHost(
		storage.Info{Namespace: ns, Name: "python", Image: "python:3.13"},
		storage.Info{Namespace: ns, Name: "steps", Image: sandbox.DefaultImage},
	)
	server := test.SetupServer(t, test.WithServerOptions(frontend.WithSandboxHost(host)))
	dir := server.Config.Paths.DAGsDir
	require.NoError(t, os.WriteFile(filepath.Join(dir, "claude.env"), []byte("ANTHROPIC_API_KEY=from-a-file\n"), 0o600))

	for _, tc := range []struct {
		file, head, with string
		// static tells that the definition alone shows that the run needs
		// no sign-in, so that the details say so too.
		static bool
	}{
		{file: "env", head: "sandbox: true\nenv:\n  - ANTHROPIC_API_KEY: a-key\n", with: "provider: claude", static: true},
		{file: "reference", head: "sandbox: true\nenv:\n  - ANTHROPIC_API_KEY: ${KEY}\n", with: "provider: claude", static: true},
		{file: "token", head: "sandbox: true\nenv:\n  - CLAUDE_CODE_OAUTH_TOKEN: a-token\n", with: "provider: claude", static: true},
		{file: "params", head: "sandbox: true\nparams:\n  - ANTHROPIC_API_KEY: a-key\n", with: "provider: claude", static: true},
		{file: "secret", head: "sandbox: true\nsecrets:\n  - name: ANTHROPIC_API_KEY\n    provider: env\n    key: KEY\n", with: "provider: claude", static: true},
		{file: "home", head: "sandbox: true\nenv:\n  - HOME: /root\n", with: "provider: codex", static: true},
		{file: "dotenv", head: "sandbox: true\ndotenv: claude.env\n", with: "provider: claude"},
		{file: "dotenvpath", head: "sandbox: true\nparams:\n  - ENV_FILE: missing.env\ndotenv: ${ENV_FILE}\n", with: "provider: claude"},
		{file: "connection", head: "sandbox: true\n", with: "provider: claude, connection: anthropic, model: sonnet", static: true},
		{file: "image", head: "sandbox: { image: alpine:3.22 }\n", with: "provider: claude", static: true},
		{file: "name", head: "params:\n  - BOX: dev\nsandbox: { name: \"${BOX}\" }\n", with: "provider: claude", static: true},
		{file: "python", head: "sandbox: { name: python }\n", with: "provider: claude"},
	} {
		writeDAG(t, dir, tc.file+".yaml", agentDAG(tc.head, tc.with))
		needs, signIns := signInsOf(t, server, tc.file)
		assert.Equal(t, !tc.static, needs, tc.file)
		assert.Empty(t, signIns.Missing, tc.file)
	}

	// A step that sets a credential of the CLI serves only itself. A step
	// in the body of a foreach step gets the env of that step, and each
	// step may read the output of another.
	writeDAG(t, dir, "steps.yaml", `sandbox: { name: steps }
steps:
  - id: keyed
    env:
      - CODEX_API_KEY: a-key
    action: harness.run
    with: { provider: codex, prompt: Review. }
  - id: each
    env:
      - ANTHROPIC_API_KEY: a-key
    foreach:
      items: [a, b]
      steps:
        - id: body
          action: harness.run
          with: { provider: claude, prompt: Review. }
  - id: token
    run: cat token
    output: CODEX_HOME
  - id: later
    action: harness.run
    with: { provider: codex, prompt: Fix. }
  - id: fix
    action: harness.run
    with: { provider: claude, prompt: Fix. }
`)
	_, signIns := signInsOf(t, server, "steps")
	assert.Equal(t, []api.MissingSignIn{{Cli: "claude", Step: "fix", Connection: true}}, signIns.Missing)

	// The default profile of the DAG gives its variables to a run that
	// names no profile, and the defaults of the namespace to every run.
	writeDAG(t, dir, "profiled.yaml", agentDAG("sandbox: true\n", "provider: claude"))
	server.Client().Post("/api/v1/profiles", api.CreateRuntimeProfileJSONRequestBody{Name: "prod"}).
		ExpectStatus(http.StatusCreated).Send(t)
	server.Client().Put("/api/v1/profiles/prod/variables/ANTHROPIC_API_KEY", api.SetRuntimeProfileVariableRequest{Value: "a-key"}).
		ExpectStatus(http.StatusOK).Send(t)
	prod := api.RuntimeProfileName("prod")
	server.Client().Put("/api/v1/dags/profiled/settings", api.UpdateDAGSettingsJSONRequestBody{Profile: &prod}).
		ExpectStatus(http.StatusOK).Send(t)
	_, signIns = signInsOf(t, server, "profiled")
	assert.Empty(t, signIns.Missing)

	writeDAG(t, dir, "global.yaml", agentDAG("sandbox: true\n", "provider: codex"))
	server.Client().Put("/api/v1/profiles/_defaults/variables/OPENAI_API_KEY", api.SetRuntimeProfileVariableRequest{Value: "a-key"}).
		ExpectStatus(http.StatusOK).Send(t)
	_, signIns = signInsOf(t, server, "global")
	assert.Equal(t, []api.MissingSignIn{{Cli: "codex", Step: "review", Connection: true}}, signIns.Missing)
	server.Client().Put("/api/v1/profiles/_defaults/variables/CODEX_API_KEY", api.SetRuntimeProfileVariableRequest{Value: "a-key"}).
		ExpectStatus(http.StatusOK).Send(t)
	_, signIns = signInsOf(t, server, "global")
	assert.Empty(t, signIns.Missing)
}

// A run that goes to a worker, which can be one of several hosts and reads
// its own .env files, and one that a person binds to a node at its start
// lack no sign-in that Dagu can tell.
func TestDAGSignIns_OtherHosts(t *testing.T) {
	t.Parallel()
	server := test.SetupServer(t, test.WithCoordinatorEnabled(), test.WithServerOptions(frontend.WithSandboxHost(newFakeSandboxHost())))
	dir := server.Config.Paths.DAGsDir
	writeDAG(t, dir, "local.yaml", agentDAG("sandbox: true\n", "provider: claude"))
	writeDAG(t, dir, "worker.yaml", agentDAG("sandbox: true\nworker_selector:\n  gpu: \"true\"\n", "provider: claude"))
	writeDAG(t, dir, "node.yaml", agentDAG("sandbox: true\nnode: required\n", "provider: claude"))

	needs, signIns := signInsOf(t, server, "local")
	assert.True(t, needs)
	assert.Len(t, signIns.Missing, 1)
	for _, file := range []string{"worker", "node"} {
		needs, signIns := signInsOf(t, server, file)
		assert.False(t, needs, file)
		assert.Empty(t, signIns.Missing, file)
	}
}

// A server on a host where Dagu never starts a sandbox, as in a container,
// names no CLI: its runs fail such a step whatever the sign-ins, and a
// sign-in cannot open there.
func TestDAGSignIns_Unsupported(t *testing.T) {
	t.Parallel()
	host := &unsupportedHost{fakeSandboxHost: newFakeSandboxHost()}
	server := test.SetupServer(t, test.WithServerOptions(frontend.WithSandboxHost(host)))
	writeDAG(t, server.Config.Paths.DAGsDir, "agents.yaml", agentDAG("sandbox: true\n", "provider: claude"))

	needs, signIns := signInsOf(t, server, "agents")
	assert.False(t, needs)
	assert.Empty(t, signIns.Missing)
}
