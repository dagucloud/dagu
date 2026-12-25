// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec093_model_connections_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/namespace"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
	"github.com/dagucloud/dagu/v2/internal/persis/file/namespaceregistry"
)

const modelKey = "sk-ant-conformance-key"

// modelHome stores the model connection anthropic-main of Spec 093's
// example in namespace ops of a new home, connected with its own key and
// served by a loopback provider that refuses every request. It returns the
// environment that points dagu at that home with connections on, with the
// provider's URL in PROVIDER_URL, and the count of the provider's requests.
func modelHome(t *testing.T) ([]string, *atomic.Int32) {
	t.Helper()
	url, requests := refusingProvider(t)
	env := modelHomeWith(t, "custom", map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolAnthropicMessages: {BaseURL: url, Auth: connection.AuthXAPIKey},
	})
	return append(env, "PROVIDER_URL="+url), requests
}

// fakeCLIs puts a fake of each CLI of names first in the PATH of env. A
// fake that runs appends a line to cli-ran.txt in its working directory, so
// no CLI of the host can run in its place.
func fakeCLIs(t *testing.T, dagu *harness.Runner, env []string, names ...string) []string {
	t.Helper()
	for _, name := range names {
		if runtime.GOOS == "windows" {
			dagu.WriteFile(filepath.Join("bin", name+".cmd"), "@echo ran>> cli-ran.txt\r\n")
		} else {
			dagu.WriteExecutable(filepath.Join("bin", name), "#!/bin/sh\necho ran >> cli-ran.txt\n")
		}
	}
	return append(env, "PATH="+dagu.ProjectPath("bin")+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// refusingProvider starts a loopback provider that counts its requests and
// refuses each one, for a test in which no request may reach a provider.
func refusingProvider(t *testing.T) (string, *atomic.Int32) {
	t.Helper()
	requests := &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		http.Error(w, "unexpected model request", http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, requests
}

// modelHomeWith is modelHome with the connection on preset, serving
// endpoints.
func modelHomeWith(t *testing.T, preset string, endpoints map[connection.Protocol]connection.ModelEndpoint) []string {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(home, "data")}}
	_, err := namespaceregistry.New(cfg.Paths.DataDir).Create(ctx, namespace.CreateInput{Name: "ops"})
	require.NoError(t, err)
	store, err := file.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)
	conn, err := store.Create(ctx, &connection.Connection{
		Namespace: "ops", Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: preset, Protocols: connection.ModelProtocols(endpoints)},
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.ModelCredential = &connection.ModelCredential{Key: modelKey, Endpoints: endpoints}
		return nil
	})
	require.NoError(t, err)
	return []string{"DAGU_HOME=" + home, "DAGU_DATA_DIR=" + cfg.Paths.DataDir, "DAGU_EXPERIMENTAL_CONNECTIONS=true"}
}

// Only the model steps use a model connection's key, so an http.request or
// a secrets entry that names one fails admission before the first step,
// and the error names the connection (Spec 093 §Fields, §Errors).
func TestModelConnectionRefusedElsewhere(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"http_request.yaml", "secrets.yaml"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			env, requests := modelHome(t)
			dagu := harness.NewRunner(t)
			result := dagu.RunWithEnv(env, "start", "--namespace", "ops", file)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(`connection "anthropic-main": a model connection serves only model steps`)
			require.NotContains(t, result.Stdout()+result.Stderr(), modelKey)
			dagu.ExpectNoFile("executed.txt")
			require.Zero(t, requests.Load())
		})
	}
}

// dagu validate accepts a chat.completion step that names a model
// connection, under with or in a model entry, and rejects one that also
// sets provider (Spec 093 §Keys, §Errors).
func TestChatConnectionValidate(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	dagu.Run("validate", "chat.yaml", "chat_fallback.yaml").ExpectExitCode(0)

	result := dagu.Run("validate", "chat_provider.yaml")
	result.ExpectExitCode(1)
	require.Contains(t, result.Stdout()+result.Stderr(),
		`a model on connection "anthropic-main" takes no provider, base_url, or api_key_name`)
}

// A chat.completion step that names a model connection passes admission
// and, in a local run, sends its model request through the gateway with the
// connection's key (Spec 094 §Local Mode). The step uses neither another
// model entry, nor the provider, base_url, and key that the DAG's llm block
// holds beside the connection it inherits, nor a key of the environment.
func TestChatConnectionRuns(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"chat.yaml", "chat_fallback.yaml", "chat_inherited.yaml"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			var keys []string
			var mu sync.Mutex
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				keys = append(keys, r.URL.Path+" "+r.Header.Get("X-Api-Key"))
				mu.Unlock()
				// A step with a fallback list asks for no stream.
				body, _ := io.ReadAll(r.Body)
				if !strings.Contains(string(body), `"stream":true`) {
					_, _ = io.WriteString(w, `{"type":"message","role":"assistant","content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}`)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = io.WriteString(w, "event: content_block_delta\n"+
					`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done"}}`+"\n\n"+
					"event: message_stop\n"+`data: {"type":"message_stop"}`+"\n\n")
			}))
			t.Cleanup(srv.Close)
			var other atomic.Int32
			decoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				other.Add(1)
				http.Error(w, "unexpected model request", http.StatusTeapot)
			}))
			t.Cleanup(decoy.Close)
			env := modelHomeWith(t, "custom", map[connection.Protocol]connection.ModelEndpoint{
				connection.ProtocolAnthropicMessages: {BaseURL: srv.URL, Auth: connection.AuthXAPIKey},
			})
			env = append(env, "LLM_BASE_URL="+decoy.URL, "ANTHROPIC_API_KEY=sk-ant-environment-key")

			dagu := harness.NewRunner(t)
			result := dagu.RunWithEnv(env, "start", "--namespace", "ops", file)
			srv.Close()
			decoy.Close()
			result.ExpectExitCode(0)
			require.Equal(t, []string{"/v1/messages " + modelKey}, keys)
			require.Zero(t, other.Load(), "the step used a provider beside its connection")
			require.NotContains(t, result.Stdout()+result.Stderr(), modelKey)
			dagu.ExpectTextFileContent("executed.txt", "executed\n")
		})
	}
}

// A chat.completion step on a model connection that serves none of its
// protocols fails admission before the first step with protocol_mismatch
// (Spec 093 §Choosing the Protocol).
func TestChatConnectionProtocolMismatch(t *testing.T) {
	t.Parallel()
	url, requests := refusingProvider(t)
	env := modelHomeWith(t, "custom", map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolOpenAIResponses: {BaseURL: url + "/v1", Auth: connection.AuthBearer},
	})
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env, "start", "--namespace", "ops", "chat.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`chat.completion cannot use connection "anthropic-main": it serves openai-responses, and chat.completion needs anthropic-messages or openai-chat`)
	dagu.ExpectNoFile("executed.txt")
	require.Zero(t, requests.Load())
}

// dagu validate accepts a harness.run step that names a model connection,
// and rejects a connection on a built-in CLI with no adapter (Spec 093
// §Keys, §Errors).
func TestHarnessConnectionValidate(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	dagu.Run("validate", "harness.yaml").ExpectExitCode(0)

	result := dagu.Run("validate", "harness_no_adapter.yaml")
	result.ExpectExitCode(1)
	require.Contains(t, result.Stdout()+result.Stderr(),
		`adapter_missing: the provider "cursor" has no adapter, so it cannot use a model connection`)
}

// A harness.run step whose provider is a reference has no adapter until the
// reference resolves, so it cannot take llm.connection under the policy, and
// it names no connection of its own. dagu validate accepts it beside a model
// connection in llm, since without the policy the step uses the CLI's own
// sign-in. With ai.require_connections, dagu validate rejects it, and a run
// fails admission before the first step with connection_required, so no CLI
// starts and the provider gets no request. dagu validate also rejects a
// connection that such a step names itself (Spec 093 §Keys, §Policy,
// §Errors).
func TestHarnessProviderReference(t *testing.T) {
	t.Parallel()
	const refusal = "a provider that is a reference cannot use a model connection"
	dagu := harness.NewRunner(t)
	configFile := dagu.ProjectPath("config_require_connections.yaml")
	dagu.Run("validate", "harness_reference.yaml").ExpectExitCode(0)

	result := dagu.Run("validate", "--config", configFile, "harness_reference.yaml")
	result.ExpectExitCode(1)
	output := result.Stdout() + result.Stderr()
	require.Contains(t, output, `step "review": field 'with.connection': connection_required`)
	require.Contains(t, output, refusal)

	env, requests := modelHome(t)
	env = fakeCLIs(t, dagu, env, "claude")
	result = dagu.RunWithEnv(env, "start", "--namespace", "ops", "--config", configFile, "harness_reference.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`step "review": field 'with.connection': connection_required`, refusal)
	dagu.ExpectNoFile("executed.txt")
	dagu.ExpectNoFile("cli-ran.txt")
	require.Zero(t, requests.Load())

	result = dagu.Run("validate", "harness_reference_connection.yaml")
	result.ExpectExitCode(1)
	require.Contains(t, result.Stdout()+result.Stderr(),
		"a step whose provider is a reference cannot have connection, since its meaning depends on the provider")
}

// A harness.run step on a model connection that serves none of its CLI's
// protocols fails admission before the first step with protocol_mismatch
// (Spec 093 §Choosing the Protocol).
func TestHarnessConnectionProtocolMismatch(t *testing.T) {
	t.Parallel()
	env, requests := modelHome(t)
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(fakeCLIs(t, dagu, env, "codex"), "start", "--namespace", "ops", "harness_codex.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`codex cannot use connection "anthropic-main": it serves anthropic-messages, and codex needs openai-responses`)
	dagu.ExpectNoFile("executed.txt")
	dagu.ExpectNoFile("cli-ran.txt")
	require.Zero(t, requests.Load())
}

// With ai.require_connections, dagu validate rejects a chat.completion step
// on the provider keys and a harness.run step on the CLI's own sign-in, and
// a run of them fails admission before the first step with
// connection_required. Without it, both are valid (Spec 093 §Policy,
// §Errors).
func TestRequireConnections(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	dagu.Run("validate", "own_sign_in.yaml").ExpectExitCode(0)

	configFile := dagu.ProjectPath("config_require_connections.yaml")
	result := dagu.Run("validate", "--config", configFile, "own_sign_in.yaml")
	result.ExpectExitCode(1)
	output := result.Stdout() + result.Stderr()
	require.Contains(t, output, `step "summarize": field 'llm.connection': connection_required`)
	require.Contains(t, output, `step "review": field 'with.connection': connection_required`)

	env, requests := modelHome(t)
	result = dagu.RunWithEnv(fakeCLIs(t, dagu, env, "claude"), "start", "--config", configFile, "own_sign_in.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`step "summarize": field 'llm.connection': connection_required`,
		`step "review": field 'with.connection': connection_required`)
	dagu.ExpectNoFile("executed.txt")
	dagu.ExpectNoFile("cli-ran.txt")
	require.Zero(t, requests.Load())
}

// With ai.require_connections, a harness.run step that names no connection
// takes llm.connection, so dagu validate accepts it, and a run fails
// admission before the first step with connection_required when the
// connection serves none of the CLI's protocols (Spec 093 §Keys).
func TestRequireConnectionsInheritsLLMConnection(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	configFile := dagu.ProjectPath("config_require_connections.yaml")
	dagu.Run("validate", "harness_inherited.yaml").ExpectExitCode(0)
	dagu.Run("validate", "--config", configFile, "harness_inherited.yaml").ExpectExitCode(0)

	env, requests := modelHome(t)
	result := dagu.RunWithEnv(fakeCLIs(t, dagu, env, "codex"), "start", "--namespace", "ops", "--config", configFile, "harness_inherited.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`step "review": field 'with.connection': connection_required`,
		`codex cannot take llm.connection "anthropic-main"`)
	dagu.ExpectNoFile("executed.txt")
	dagu.ExpectNoFile("cli-ran.txt")
	require.Zero(t, requests.Load())
}

// A value of the block ai out of its range stops Dagu at start, naming the
// key, the range, and the value. An unknown key of the block is a warning,
// and Dagu starts (Spec 093 §Configuration).
func TestAIConfiguration(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	result := dagu.Run("config", "--config", dagu.ProjectPath("config_ai_out_of_range.yaml"))
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`"ai.models_timeout_sec"`, "an integer from 1 to 300", "got 0")

	result = dagu.Run("config", "--config", dagu.ProjectPath("config_ai_unknown_key.yaml"))
	result.ExpectExitCode(0)
	require.Contains(t, result.Stdout()+result.Stderr(), "ai.relay")
	require.Contains(t, result.Stdout()+result.Stderr(), "in the block ai is ignored")
}

// dagu config --values prints each key of the block ai with the value that
// applies and its source (Spec 093 §Configuration).
func TestAIConfigValues(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	result := dagu.Run("config", "--values", "--config", dagu.ProjectPath("config_require_connections.yaml"))
	result.ExpectExitCode(0)
	out := strings.Join(strings.Fields(result.Stdout()), " ")
	require.Contains(t, out, "ai.models_refresh_hours 24 default")
	require.Contains(t, out, "ai.models_timeout_sec 20 default")
	require.Contains(t, out, "ai.require_connections true file")
}
