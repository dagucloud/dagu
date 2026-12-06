// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec093_model_connections_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/persis/file"
)

const modelKey = "sk-ant-conformance-key"

// modelHome stores the model connection anthropic-main of Spec 093's
// example in workspace ops of a new home, connected with its own key, and
// returns the environment that points dagu at that home with connections
// on.
func modelHome(t *testing.T) []string {
	t.Helper()
	return modelHomeWith(t, "anthropic", map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolAnthropicMessages: {BaseURL: "https://api.anthropic.com", Auth: connection.AuthXAPIKey},
	})
}

// modelHomeWith is modelHome with the connection on preset, serving
// endpoints.
func modelHomeWith(t *testing.T, preset string, endpoints map[connection.Protocol]connection.ModelEndpoint) []string {
	t.Helper()
	ctx := context.Background()
	home := t.TempDir()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(home, "data")}}
	store, err := file.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)
	conn, err := store.Create(ctx, &connection.Connection{
		Workspace: "ops", Name: "anthropic-main", Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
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
			env := modelHome(t)
			dagu := harness.NewRunner(t)
			result := dagu.RunWithEnv(env, "start", file)
			result.ExpectNonZeroExitCode()
			result.ExpectStderrContains(`connection "anthropic-main": a model connection serves only model steps`)
			require.NotContains(t, result.Stdout()+result.Stderr(), modelKey)
			dagu.ExpectNoFile("executed.txt")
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

// A chat.completion step that names a model connection passes admission,
// so the first step runs, and in a local run then fails before any model
// request, naming the step and the connection: this version has no model
// gateway (Spec 094 §Local Mode). The step uses neither the connection's
// base URL, nor another model entry, nor the provider, base_url, and key
// that the DAG's llm block holds beside the connection it inherits.
func TestChatConnectionRefused(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"chat.yaml", "chat_fallback.yaml", "chat_inherited.yaml"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				http.Error(w, "unexpected model request", http.StatusTeapot)
			}))
			t.Cleanup(srv.Close)
			env := modelHomeWith(t, "custom", map[connection.Protocol]connection.ModelEndpoint{
				connection.ProtocolAnthropicMessages: {BaseURL: srv.URL, Auth: connection.AuthXAPIKey},
			})
			env = append(env, "LLM_BASE_URL="+srv.URL, "ANTHROPIC_API_KEY=sk-ant-environment-key")

			dagu := harness.NewRunner(t)
			result := dagu.RunWithEnv(env, "start", file)
			srv.Close()
			require.Zero(t, requests.Load(), "the step sent a model request")
			result.ExpectNonZeroExitCode()
			require.Contains(t, result.Stdout()+result.Stderr(),
				`step "summarize": connection "anthropic-main": the model gateway is not available in this version of Dagu`)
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
	env := modelHomeWith(t, "openai", map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolOpenAIResponses: {BaseURL: "https://api.openai.com/v1", Auth: connection.AuthBearer},
	})
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env, "start", "chat.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`chat.completion cannot use connection "anthropic-main": it serves openai-responses, and chat.completion needs anthropic-messages or openai-chat`)
	dagu.ExpectNoFile("executed.txt")
}

// dagu validate accepts a harness.run step that names a model connection,
// or takes llm.connection as an untrusted step, also through a provider
// that is a reference, and rejects a connection on a built-in CLI with no
// adapter (Spec 093 §Keys, §Errors).
func TestHarnessConnectionValidate(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	dagu.Run("validate", "harness.yaml", "harness_inherited.yaml", "harness_reference.yaml").ExpectExitCode(0)

	result := dagu.Run("validate", "harness_no_adapter.yaml")
	result.ExpectExitCode(1)
	require.Contains(t, result.Stdout()+result.Stderr(),
		`adapter_missing: the provider "gemini" has no adapter, so it cannot use a model connection`)
}

// A harness.run step that uses a model connection, its own or the DAG's
// llm.connection on an untrusted step, also after its provider reference
// resolves, passes admission, so the first step runs, and in a local run
// then fails before the CLI starts, naming the step and the connection:
// this version has no model gateway (Spec 094 §Local Mode). The CLI never
// runs with its own sign-in or a provider key of the environment.
func TestHarnessConnectionRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake CLI is a shell script")
	}
	t.Parallel()
	for _, file := range []string{"harness.yaml", "harness_inherited.yaml", "harness_reference.yaml"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			dagu := harness.NewRunner(t)
			dagu.WriteExecutable("bin/claude", "#!/bin/sh\necho ran >> "+dagu.ProjectPath("cli-ran.txt")+"\n")
			env := append(modelHome(t),
				"PATH="+dagu.ProjectPath("bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
				"ANTHROPIC_API_KEY=sk-ant-environment-key")

			// Isolation off lets an untrusted step reach its executor
			// without a restricted user (Spec 103).
			result := dagu.RunWithEnv(env, "start", "--config", "untrusted_off_config.yaml", file)
			result.ExpectNonZeroExitCode()
			require.Contains(t, result.Stdout()+result.Stderr(),
				`step "review": connection "anthropic-main": the model gateway is not available in this version of Dagu`)
			require.NotContains(t, result.Stdout()+result.Stderr(), modelKey)
			dagu.ExpectTextFileContent("executed.txt", "executed\n")
			dagu.ExpectNoFile("cli-ran.txt")
		})
	}
}

// A harness.run step on a model connection that serves none of its CLI's
// protocols fails admission before the first step with protocol_mismatch
// (Spec 093 §Choosing the Protocol).
func TestHarnessConnectionProtocolMismatch(t *testing.T) {
	t.Parallel()
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(modelHome(t), "start", "harness_codex.yaml")
	result.ExpectNonZeroExitCode()
	result.ExpectStderrContains(`codex cannot use connection "anthropic-main": it serves anthropic-messages, and codex needs openai-responses`)
	dagu.ExpectNoFile("executed.txt")
}
