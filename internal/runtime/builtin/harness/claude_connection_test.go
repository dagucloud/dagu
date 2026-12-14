// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package harness

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/aigateway"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/connection/broker"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/runtime"
	"github.com/dagucloud/dagu/v2/internal/runtime/executor"
)

const (
	connectionKey  = "sk-ant-connection-key"
	environmentKey = "sk-ant-environment-key"
)

// fakeCLI is a CLI that writes its arguments, a copy of the file of
// --mcp-config, its working directory, its stdin, the listing of the config directory that
// $CONFIG_ENV names, and its environment to $OUT, prints $OUT and the value
// of the variable that $PRINT_ENV names when it is set, prints $OUT/init
// when there is one and then writes $OUT/init.done, then waits until
// $OUT/exit holds its exit code. It prints $OUT/stream, when there is one,
// before it exits.
const fakeCLI = `#!/bin/sh
printf '%s\n' "$@" > "$OUT/args"
pwd > "$OUT/pwd"
cat > "$OUT/stdin"
prev=; for arg; do [ "$prev" = --mcp-config ] && cp "$arg" "$OUT/mcp.json"; prev=$arg; done
eval "ls -A \"\$$CONFIG_ENV\"" > "$OUT/config"
env > "$OUT/env.tmp" && mv "$OUT/env.tmp" "$OUT/env"
if [ -n "$PRINT_ENV" ]; then eval "printf '%s %s\n' \"\$OUT\" \"\$$PRINT_ENV\""; fi
if [ -f "$OUT/init" ]; then cat "$OUT/init"; : > "$OUT/init.done"; fi
while [ ! -f "$OUT/exit" ]; do sleep 0.05; done
if [ -f "$OUT/stream" ]; then cat "$OUT/stream"; fi
exit "$(cat "$OUT/exit")"
`

// fakeCLIDirs holds, for each CLI of testCLIs, a folder with only its fake
// CLI. TestMain writes them before any test starts: a child that another
// test forks while a test writes an executable can hold the file open for
// writing, and then starting it fails with "text file busy".
var fakeCLIDirs = map[string]string{}

func TestMain(m *testing.M) {
	root, err := os.MkdirTemp("", "harness-fake-cli-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for name := range testCLIs {
		dir := filepath.Join(root, name)
		if err = os.Mkdir(dir, 0o750); err == nil {
			err = os.WriteFile(filepath.Join(dir, name), []byte(fakeCLI), 0o755)
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fakeCLIDirs[name] = dir
	}
	code := m.Run()
	_ = os.RemoveAll(root)
	os.Exit(code)
}

// testCLI is what a test of a CLI's adapter needs: the protocol and auth of
// its connection, and the variable of its config directory.
type testCLI struct {
	protocol  connection.Protocol
	auth      connection.Auth
	configEnv string
}

var testCLIs = map[string]testCLI{
	"claude": {protocol: connection.ProtocolAnthropicMessages, auth: connection.AuthXAPIKey, configEnv: "CLAUDE_CONFIG_DIR"},
	"codex":  {protocol: connection.ProtocolOpenAIResponses, auth: connection.AuthBearer, configEnv: "CODEX_HOME"},
	// opencode keeps its config and its login below XDG_CONFIG_HOME and
	// XDG_DATA_HOME, which name the same folder of the attempt.
	"opencode": {protocol: connection.ProtocolOpenAIChat, auth: connection.AuthBearer, configEnv: "XDG_DATA_HOME"},
	"pi":       {protocol: connection.ProtocolOpenAIResponses, auth: connection.AuthBearer, configEnv: "PI_CODING_AGENT_DIR"},
}

// cliRun is a harness.run step of a fake CLI on the model connection
// anthropic-main, whose provider records the key of each request.
type cliRun struct {
	ctx    context.Context
	out    string
	exec   executor.Executor
	stdout strings.Builder
	stderr lockedBuilder
	maskMu sync.Mutex
	masked []string
	keys   chan string
	// status, when set, is the status of each answer of the provider.
	status atomic.Int32
}

// lockedBuilder is a step log that takes concurrent writes.
type lockedBuilder struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuilder) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuilder) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// modelConnections hands out the one model connection of a run, and the mcp
// connection docs of the MCP gateway.
type modelConnections struct {
	runtime.Connections
	conn *connection.Connection
}

func (c modelConnections) Connection(_ context.Context, name string) (*connection.Connection, error) {
	switch name {
	case c.conn.Name:
		return c.conn, nil
	case gatewayConnection:
		return &connection.Connection{Workspace: "ops", Name: name, Provider: connection.ProviderMCP}, nil
	}
	return nil, connection.ErrNotFound
}

// modelKeys holds the key of anthropic-main and its endpoint for the
// protocol of cli.
type modelKeys struct {
	baseURL string
	cli     testCLI
}

func (k modelKeys) ModelKey(context.Context, *connection.Connection) (broker.ModelKey, error) {
	return broker.ModelKey{Credential: connection.ModelCredential{Key: connectionKey, Endpoints: map[connection.Protocol]connection.ModelEndpoint{
		k.cli.protocol: {BaseURL: k.baseURL, Auth: k.cli.auth},
	}}}, nil
}

func (modelKeys) ModelKeyRejected(context.Context, *connection.Connection, int64) error { return nil }

// localGateway is the gateway of a local run.
type localGateway struct{ local *aigateway.Local }

func (g localGateway) Transport(step string, conn *connection.Connection, protocol connection.Protocol, stepLog io.Writer) runtime.ModelTransport {
	return g.local.Transport(step, conn, protocol, stepLog)
}

// newClaudeRun prepares the step with config in a run whose environment
// holds a provider key, other credentials of the CLI, and a config
// directory of the user. allowedModels bounds the connection.
func newClaudeRun(t *testing.T, config map[string]any, allowedModels ...string) *cliRun {
	t.Helper()
	run, err := setUpCLI(t, "claude", config, allowedModels)
	require.NoError(t, err)
	return run
}

// setUpCLI is newClaudeRun for the fake of cli, in a run with opts, and
// returns the error of the step's set-up.
func setUpCLI(t *testing.T, name string, config map[string]any, allowedModels []string, opts ...runtime.ContextOption) (*cliRun, error) {
	t.Helper()
	return setUpStep(t, name, ir.Step{
		Name:           "review",
		Commands:       []ir.CommandEntry{{Command: "Review."}},
		ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: config},
	}, allowedModels, opts...)
}

// setUpStep is setUpCLI for step.
func setUpStep(t *testing.T, name string, step ir.Step, allowedModels []string, opts ...runtime.ContextOption) (*cliRun, error) {
	t.Helper()
	return setUpStepIn(t, context.Background(), name, step, allowedModels, opts...)
}

// setUpStepIn is setUpStep in a run whose context derives from base.
func setUpStepIn(t *testing.T, base context.Context, name string, step ir.Step, allowedModels []string, opts ...runtime.ContextOption) (*cliRun, error) {
	t.Helper()
	if goruntime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	cli := testCLIs[name]
	run := &cliRun{out: t.TempDir(), keys: make(chan string, 8)}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("X-Api-Key")
		if cli.auth == connection.AuthBearer {
			key = strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		}
		run.keys <- key
		if status := run.status.Load(); status != 0 {
			http.Error(w, `{"type":"error","error":{"type":"authentication_error"}}`, int(status))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"type":"message","content":[{"type":"text","text":"done"}]}`)
	}))
	t.Cleanup(provider.Close)

	gateway, err := aigateway.New(aigateway.Config{Keys: modelKeys{baseURL: provider.URL, cli: cli}})
	require.NoError(t, err)
	conn := &connection.Connection{
		Workspace: "ops", Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "custom", AllowedModels: allowedModels, Protocols: map[connection.Protocol]connection.ModelProtocol{
			cli.protocol: {Origin: provider.URL, Auth: cli.auth},
		}},
	}
	binDir := fakeCLIDirs[name]

	dag := &ir.DAG{Name: "release", WorkingDir: t.TempDir(), LLM: &ir.LLMConfig{Connection: "anthropic-main", Model: "claude-sonnet-4-6"}}
	ctx := runtime.NewContext(base, dag, "run-1", "", append([]runtime.ContextOption{
		runtime.WithEnvVars(
			"PATH="+binDir+":/usr/bin:/bin", "OUT="+run.out, "CONFIG_ENV="+cli.configEnv,
			"ANTHROPIC_API_KEY="+environmentKey, "ANTHROPIC_AUTH_TOKEN=token", "ANTHROPIC_BASE_URL=https://proxy.example",
			"CLAUDE_CODE_USE_BEDROCK=1", "CLAUDE_CODE_OAUTH_TOKEN=oauth", "CLAUDE_CONFIG_DIR=/home/user/.claude",
			"NO_PROXY=example.org", "CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST=",
			"OPENAI_API_KEY="+environmentKey, "OPENAI_BASE_URL=https://proxy.example", "CODEX_API_KEY="+environmentKey,
			"Openai_Org_Id=org", "CODEX_HOME=/home/user/.codex", "MODEL_RELAY_API_KEY=stale",
			"OPENCODE_API_KEY="+environmentKey, `OPENCODE_AUTH_CONTENT={"anthropic":{"type":"api","key":"`+environmentKey+`"}}`,
			"OPENCODE_CONFIG_DIR=/home/user/.opencode", "Opencode_Config_Content={}", `OPENCODE_PERMISSION={"bash":"deny"}`,
			"XDG_CONFIG_HOME=/home/user/.config", "XDG_DATA_HOME=/home/user/.local/share",
			"PI_CODING_AGENT_DIR=/home/user/.pi/agent", "Pi_Package_Dir=/opt/pi", "PI_OFFLINE=1",
			"PI_CODING_AGENT_SESSION_DIR=/home/user/.pi/sessions",
		),
		runtime.WithModelGateway(localGateway{local: aigateway.NewLocal(gateway, "run-1", "release")}),
		runtime.WithConnections(modelConnections{conn: conn}),
	}, opts...)...)
	run.ctx = runtime.WithEnv(ctx, runtime.NewEnv(ctx, step))

	run.exec, err = newHarness(run.ctx, step)
	if err != nil {
		return nil, err
	}
	run.exec.SetStdout(&run.stdout)
	run.exec.SetStderr(&run.stderr)
	run.exec.(executor.SecretMaskerAware).SetSecretMasker(func(values ...string) {
		run.maskMu.Lock()
		defer run.maskMu.Unlock()
		run.masked = append(run.masked, values...)
	})
	return run, nil
}

// start runs the step in ctx, a context of the run, until the CLI waits,
// and returns the CLI's environment and the channel of the step's result.
func (r *cliRun) start(t *testing.T, ctx context.Context) (map[string]string, <-chan error) {
	t.Helper()
	// The step, its CLI, and its relay end with the test on every exit.
	ctx, cancel := context.WithCancel(ctx)
	done, finished := make(chan error, 1), make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-finished
	})
	go func() {
		defer close(finished)
		done <- r.exec.Run(ctx)
	}()
	// The CLI writes env when it starts. Only the deadline of the test binary
	// bounds the wait, which a slow runner can make long; a step that ends
	// first fails the test at once.
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	var data []byte
	for {
		var err error
		if data, err = os.ReadFile(filepath.Join(r.out, "env")); err == nil {
			break
		}
		select {
		case <-finished:
			require.FailNow(t, "the step ended before the CLI started", "%v", <-done)
		case <-tick.C:
		}
	}
	env := map[string]string{}
	for line := range strings.SplitSeq(string(data), "\n") {
		if key, value, ok := strings.Cut(line, "="); ok {
			env[key] = value
		}
	}
	return env, done
}

// exit makes the CLI exit with code. The file appears whole, so the CLI
// never reads it half written.
func (r *cliRun) exit(t *testing.T, code string) {
	t.Helper()
	tmp := filepath.Join(r.out, "exit.tmp")
	require.NoError(t, os.WriteFile(tmp, []byte(code), 0o600))
	require.NoError(t, os.Rename(tmp, filepath.Join(r.out, "exit")))
}

func (r *cliRun) file(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.out, name))
	require.NoError(t, err)
	return string(data)
}

// message sends a message request to the relay as the CLI would.
func message(t *testing.T, env map[string]string, model string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, env["ANTHROPIC_BASE_URL"]+"/v1/messages", strings.NewReader(`{"model":"`+model+`"}`))
	require.NoError(t, err)
	req.Header.Set("X-Api-Key", env["ANTHROPIC_API_KEY"])
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	require.NoError(t, err)
	return resp
}

// relayConn opens a connection to the relay at address, which the test
// holds while the attempt runs. A test checks that the relay closes it
// rather than dial the released port, which another listener can take.
func relayConn(t *testing.T, address string) net.Conn {
	t.Helper()
	conn, err := net.DialTimeout("tcp", strings.TrimPrefix(address, "http://"), time.Second)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

// closedByRelay reports whether the relay closed conn: a read ends with an
// error other than a timeout.
func closedByRelay(conn net.Conn) bool {
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	_, err := conn.Read(make([]byte, 1))
	netErr, ok := errors.AsType[net.Error](err)
	return err != nil && (!ok || !netErr.Timeout())
}

// An attempt of claude on a model connection gets the relay of its attempt
// as its only route and credential, an empty config directory of its own,
// the model of the DAG's llm block, and no connection flag. A request with
// the relay secret reaches the provider with the connection's key, and the
// relay and the config directory end with the attempt (Spec 093 "Adapters").
func TestClaudeConnection(t *testing.T) {
	t.Parallel()
	run := newClaudeRun(t, map[string]any{"provider": "claude", "connection": "anthropic-main"})
	env, done := run.start(t, run.ctx)

	baseURL, secret := env["ANTHROPIC_BASE_URL"], env["ANTHROPIC_API_KEY"]
	assert.True(t, strings.HasPrefix(baseURL, "http://127.0.0.1:"), baseURL)
	assert.Len(t, secret, 43, "32 random bytes")
	run.maskMu.Lock()
	assert.Equal(t, []string{secret}, run.masked, "the step's logs mask the relay secret")
	run.maskMu.Unlock()
	for _, name := range []string{"ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_OAUTH_TOKEN"} {
		assert.NotContains(t, env, name)
	}
	assert.Equal(t, "1", env["CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST"], "no settings file, managed ones included, routes the CLI")
	assert.Equal(t, "example.org,127.0.0.1,localhost", env["NO_PROXY"])
	assert.Equal(t, env["NO_PROXY"], env["no_proxy"])
	configDir := env["CLAUDE_CONFIG_DIR"]
	assert.NotEqual(t, "/home/user/.claude", configDir)
	assert.Empty(t, run.file(t, "config"), "the config directory holds no login and no settings")
	args := run.file(t, "args")
	assert.Equal(t, "-p\nReview.\n--model\nclaude-sonnet-4-6\n--setting-sources\nuser\n", args)
	assert.NotContains(t, args, secret)

	resp := message(t, env, "claude-sonnet-4-6")
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Contains(t, string(body), "done")
	assert.Equal(t, connectionKey, <-run.keys, "the provider gets the connection's key")

	relayed := relayConn(t, baseURL)
	run.exit(t, "0")
	require.NoError(t, <-done)
	assert.True(t, closedByRelay(relayed), "the relay ends with the attempt")
	assert.NoDirExists(t, configDir)
	assert.NotContains(t, run.stdout.String()+run.stderr.String(), connectionKey)
}

// The spool of the CLI's stdout keeps it masked, so the relay secret that the
// CLI prints never reaches the disk while the CLI runs.
func TestStdoutSpoolMasked(t *testing.T) {
	t.Parallel()
	printSecret := runtime.WithEnvVars("PRINT_ENV=ANTHROPIC_API_KEY")
	for name, setUp := range map[string]func(t *testing.T) *cliRun{
		"harness.run": func(t *testing.T) *cliRun {
			run, err := setUpCLI(t, "claude", map[string]any{"provider": "claude", "connection": "anthropic-main"}, nil, printSecret)
			require.NoError(t, err)
			return run
		},
		"agent.run": func(t *testing.T) *cliRun {
			return newAgentRun(t, ir.AgentRun{Connection: "anthropic-main", Model: "claude-sonnet-4-6", Prompt: "Review."}, nil, printSecret)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run := setUp(t)
			env, done := run.start(t, run.ctx)
			secret := env["ANTHROPIC_API_KEY"]
			require.NotEmpty(t, secret)
			assert.NotContains(t, spoolHolding(t, run.out+" "), secret)
			run.exit(t, "0")
			<-done
		})
	}
}

// spoolHolding waits until a stdout spool of this process holds marker, and
// returns its text.
func spoolHolding(t *testing.T, marker string) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		paths, err := filepath.Glob(filepath.Join(os.TempDir(), "dagu-harness-stdout-*"))
		require.NoError(t, err)
		for _, path := range paths {
			if data, err := os.ReadFile(path); err == nil && strings.Contains(string(data), marker) {
				return string(data)
			}
		}
		require.True(t, time.Now().Before(deadline), "no stdout spool holds %q", marker)
		time.Sleep(20 * time.Millisecond)
	}
}

// A failed attempt names the connection and the reason that the gateway gave
// its latest request, and the step log names the refused request.
func TestClaudeConnectionFailure(t *testing.T) {
	t.Parallel()
	run := newClaudeRun(t, map[string]any{"provider": "claude", "connection": "anthropic-main", "model": "claude-opus-4-6"}, "claude-sonnet-4-6")
	env, done := run.start(t, run.ctx)

	resp := message(t, env, "claude-opus-4-6")
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	run.exit(t, "1")
	err := <-done
	require.ErrorContains(t, err, `connection "anthropic-main": model_not_allowed: model "claude-opus-4-6" is not in allowed_models`)
	assert.Contains(t, run.stderr.String(), "model request POST /v1/messages: model_not_allowed")
	assert.Empty(t, run.keys, "the provider got no request")
}

// A canceled step ends the relay and removes the config directory.
func TestClaudeConnectionCancel(t *testing.T) {
	t.Parallel()
	run := newClaudeRun(t, map[string]any{"provider": "claude", "connection": "anthropic-main"})
	ctx, cancel := context.WithCancel(run.ctx)
	env, done := run.start(t, ctx)
	relayed := relayConn(t, env["ANTHROPIC_BASE_URL"])
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	assert.True(t, closedByRelay(relayed), "the relay ends with the step")
	assert.NoDirExists(t, env["CLAUDE_CONFIG_DIR"])
}

// A model ID passes as written, also one that YAML would read as another
// type, so the CLI never falls back to its default model.
func TestClaudeConnectionModelID(t *testing.T) {
	t.Parallel()
	run := newClaudeRun(t, map[string]any{"provider": "claude", "connection": "anthropic-main", "model": "false"})
	_, done := run.start(t, run.ctx)
	run.exit(t, "0")
	require.NoError(t, <-done)
	assert.Contains(t, run.file(t, "args"), "--model\nfalse\n")
}

// An alias passes to the CLI unchanged. The CLI resolves it and sends the
// model ID, which allowed_models checks: the gateway accepts the listed ID
// and refuses the alias itself (Spec 093 "CLIs" and "Model Traffic").
func TestClaudeConnectionAlias(t *testing.T) {
	t.Parallel()
	run := newClaudeRun(t, map[string]any{"provider": "claude", "connection": "anthropic-main", "model": "sonnet"}, "claude-sonnet-4-6")
	env, done := run.start(t, run.ctx)
	assert.Contains(t, run.file(t, "args"), "--model\nsonnet\n")

	resp := message(t, env, "claude-sonnet-4-6")
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode, "the resolved ID is in allowed_models")
	assert.Equal(t, connectionKey, <-run.keys)

	resp = message(t, env, "sonnet")
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusBadRequest, resp.StatusCode)
	assert.Contains(t, run.stderr.String(), `model request POST /v1/messages: model_not_allowed: model "sonnet" is not in allowed_models`)
	assert.Empty(t, run.keys, "the provider got no request for the alias")

	run.exit(t, "0")
	require.NoError(t, <-done)
}

// With ai.require_connections, an attempt of claude that names no
// connection takes llm.connection and llm.model of the DAG, and runs
// through the relay of its attempt with the connection's key. Without the
// policy, it keeps the CLI's own sign-in (Spec 093 "Keys").
func TestClaudeTakesLLMConnectionUnderPolicy(t *testing.T) {
	t.Parallel()
	step := ir.Step{
		Name:           "review",
		Commands:       []ir.CommandEntry{{Command: "Review."}},
		ExecutorConfig: ir.ExecutorConfig{Type: "harness", Config: map[string]any{"provider": "claude"}},
	}
	required := config.WithConfig(context.Background(), &config.Config{AI: config.AIConfig{RequireConnections: true}})
	run, err := setUpStepIn(t, required, "claude", step, nil)
	require.NoError(t, err)
	env, done := run.start(t, run.ctx)
	assert.True(t, strings.HasPrefix(env["ANTHROPIC_BASE_URL"], "http://127.0.0.1:"), env["ANTHROPIC_BASE_URL"])
	assert.Equal(t, "-p\nReview.\n--model\nclaude-sonnet-4-6\n--setting-sources\nuser\n", run.file(t, "args"))
	resp := message(t, env, "claude-sonnet-4-6")
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, connectionKey, <-run.keys, "the provider gets the connection's key")
	run.exit(t, "0")
	require.NoError(t, <-done)

	run, err = setUpStep(t, "claude", step, nil)
	require.NoError(t, err)
	env, done = run.start(t, run.ctx)
	assert.Equal(t, environmentKey, env["ANTHROPIC_API_KEY"], "the CLI keeps its own sign-in")
	assert.Equal(t, "https://proxy.example", env["ANTHROPIC_BASE_URL"])
	run.exit(t, "0")
	require.NoError(t, <-done)
}

// The environment of the deployment can carry a model route of the egress proxy
// and a credential. The step replaces them (Spec 094, "Client settings").
func TestRelayEnvironmentReplacesTheRouteOfTheDeployment(t *testing.T) {
	t.Parallel()

	env := relayEnvironment([]string{
		"PATH=/usr/bin",
		"ANTHROPIC_BASE_URL=http://egress-proxy:8080",
		"ANTHROPIC_API_KEY=placeholder-of-the-proxy",
		"ANTHROPIC_AUTH_TOKEN=token",
		"CLAUDE_CODE_OAUTH_TOKEN=oauth",
		// Each of these gives the CLI a route that skips the relay.
		"CLAUDE_CODE_USE_BEDROCK=1",
		"CLAUDE_CODE_USE_VERTEX=1",
		"ANTHROPIC_BEDROCK_BASE_URL=https://bedrock.example",
		"ANTHROPIC_VERTEX_PROJECT_ID=p",
		// Windows reads a variable in any letter case.
		"Anthropic_Auth_Token=token",
		"NO_PROXY=10.0.0.0/8, example.org",
		"no_proxy=localhost",
		"No_Proxy=internal.example",
		"HTTPS_PROXY=http://egress-proxy:3128",
	}, "http://127.0.0.1:4242", "the-secret")

	got := map[string][]string{}
	for _, entry := range env {
		key, value, _ := strings.Cut(entry, "=")
		got[key] = append(got[key], value)
	}
	assert.Equal(t, []string{"http://127.0.0.1:4242"}, got["ANTHROPIC_BASE_URL"])
	assert.Equal(t, []string{"the-secret"}, got["ANTHROPIC_API_KEY"])
	assert.Empty(t, got["ANTHROPIC_AUTH_TOKEN"])
	assert.Empty(t, got["Anthropic_Auth_Token"])
	assert.Empty(t, got["CLAUDE_CODE_OAUTH_TOKEN"])
	for _, name := range []string{"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "ANTHROPIC_BEDROCK_BASE_URL", "ANTHROPIC_VERTEX_PROJECT_ID"} {
		assert.Empty(t, got[name], name)
	}
	assert.Equal(t, []string{"/usr/bin"}, got["PATH"])
	assert.Equal(t, []string{"http://egress-proxy:3128"}, got["HTTPS_PROXY"], "the proxy for other traffic stays")
	assert.Equal(t, []string{"10.0.0.0/8,example.org,localhost,internal.example,127.0.0.1"}, got["NO_PROXY"])
	assert.Empty(t, got["No_Proxy"])
	assert.Equal(t, got["NO_PROXY"], got["no_proxy"])
}
