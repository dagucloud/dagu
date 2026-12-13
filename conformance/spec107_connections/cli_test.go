// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec107_connections_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/secret"
)

const (
	cliClientID     = "123-abc.apps.googleusercontent.com"
	cliClientSecret = "GOCSPX-conformance-secret"
)

// dagu connection calls the REST API of the server that this host's
// configuration describes (Spec 107 §CLI). With a desktop client and no
// browser, add registers the client file, creates the connection, and
// shows the redirect URI to register and the client ID before consent. A
// sign-in that gets no pasted address is cancelled on the server, and the
// connection stays pending, as list and show report, until remove deletes
// it. The app it registered can be removed once no connection uses it. No
// output holds the client secret.
func TestConnectionCLI(t *testing.T) {
	t.Parallel()

	_, home, store := newHome(t)
	dagu := harness.NewRunner(t)
	port := harness.FreePort(t)
	env := append(home, "DAGU_AUTH_MODE=none", "DAGU_HOST=127.0.0.1", fmt.Sprintf("DAGU_PORT=%d", port))
	server := dagu.StartWithEnv(env, "server")
	defer server.Stop()
	waitForListener(t, server, fmt.Sprintf("127.0.0.1:%d", port))

	dagu.WriteFile("client.json", fmt.Sprintf(`{"installed":{"client_id":%q,"client_secret":%q,"redirect_uris":["http://localhost"]}}`,
		cliClientID, cliClientSecret))
	add := dagu.RunWithStdin(env, strings.NewReader(""), "connection", "add", "google", "work",
		"--services", "gmail", "--client-file", dagu.ProjectPath("client.json"), "--no-browser")
	add.ExpectNonZeroExitCode()
	for _, want := range []string{
		"Register this redirect URI in the client: http://127.0.0.1:1/oauth/callback",
		"Client ID: " + cliClientID,
		"https://accounts.google.com/",
	} {
		require.Contains(t, add.Stdout(), want)
	}
	add.ExpectStderrContains("sign-in cancelled", "Connection work stays pending")
	add.ExpectStdoutNotContains(cliClientSecret)
	add.ExpectStderrNotContains(cliClientSecret)

	ctx := context.Background()
	conn, err := store.Get(ctx, connection.Key{Workspace: secret.GlobalWorkspace, Name: "work"})
	require.NoError(t, err)
	state, err := store.TokenState(ctx, conn)
	require.NoError(t, err)
	require.Equal(t, connection.TokenStatusPending, state.Status)
	require.NotNil(t, state.Session)
	require.Equal(t, connection.SessionPhaseFailed, state.Session.Phase)
	require.Equal(t, "cancelled", state.Session.Reason)

	// The read commands show the pending connection and its app, and the
	// redirect modes the server offers, without the secret.
	for _, read := range []struct {
		args []string
		want []string
	}{
		{[]string{"connection", "list"}, []string{"work", "google", "pending", "gmail"}},
		{[]string{"connection", "show", "work"}, []string{"Status:", "pending", "App:", "work ("}},
		{[]string{"connection", "apps", "list"}, []string{cliClientID, "desktop"}},
		{[]string{"connection", "providers"}, []string{"paste", "http://127.0.0.1:1/oauth/callback", "gmail"}},
	} {
		result := dagu.RunWithEnv(env, read.args...)
		result.ExpectExitCode(0)
		for _, want := range read.want {
			require.Contains(t, result.Stdout(), want, read.args)
		}
		result.ExpectStdoutNotContains(cliClientSecret)
	}

	// An app in use cannot be removed, and the refusal names its
	// connections.
	inUse := dagu.RunWithEnv(env, "connection", "apps", "remove", "work")
	inUse.ExpectNonZeroExitCode()
	inUse.ExpectStderrContains("is used by connections global/work")

	// Try it prints the output an mcp.call step writes, here the auth
	// error of a connection that never signed in, and fails.
	call := dagu.RunWithEnv(env, "connection", "call", "work", "--server", "gmail", "--tool", "search_threads", "--yes")
	call.ExpectNonZeroExitCode()
	require.Contains(t, call.Stdout(), `"detail": "reconnect_required"`)
	call.ExpectStderrContains("auth: ")
	call.ExpectStdoutNotContains(cliClientSecret)

	remove := dagu.RunWithEnv(env, "connections", "remove", "work", "--yes")
	remove.ExpectExitCode(0)
	require.Contains(t, remove.Stdout(), "Connection work was removed.")

	reconnect := dagu.RunWithEnv(env, "connection", "reconnect", "work")
	reconnect.ExpectNonZeroExitCode()
	reconnect.ExpectStderrContains("Connection not found")

	removeApp := dagu.RunWithEnv(env, "connection", "apps", "remove", "work")
	removeApp.ExpectExitCode(0)
	require.Contains(t, removeApp.Stdout(), "OAuth app work (")
}

// add model reads a model connection's key from stdin, show and list
// print its preset, origin, and when the key was set, and rotate replaces
// the key, read from stdin again (Spec 107 §CLI, Spec 093 §Credentials).
// test reads the connection's models from its provider with the key, and
// the server's catalog route returns them (Spec 093 §Models List). No
// output holds either key.
func TestModelConnectionCLI(t *testing.T) {
	t.Parallel()
	const (
		firstKey   = "sk-conformance-first"
		rotatedKey = "sk-conformance-rotated"
	)
	var mu sync.Mutex
	var reads []string
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		reads = append(reads, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.WriteString(w, `{"object":"list","data":[{"id":"llama-4"}]}`)
	}))
	defer provider.Close()
	readKeys := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), reads...)
	}

	_, home, store := newHome(t)
	dagu := harness.NewRunner(t)
	port := harness.FreePort(t)
	env := append(home, "DAGU_AUTH_MODE=none", "DAGU_HOST=127.0.0.1", fmt.Sprintf("DAGU_PORT=%d", port))
	server := dagu.StartWithEnv(env, "server")
	defer server.Stop()
	waitForListener(t, server, fmt.Sprintf("127.0.0.1:%d", port))

	noKey := func(result *harness.Result) {
		t.Helper()
		result.ExpectStdoutNotContains(firstKey, rotatedKey)
		result.ExpectStderrNotContains(firstKey, rotatedKey)
	}
	add := dagu.RunWithStdin(env, strings.NewReader(firstKey+"\n"), "connection", "add", "model", "local-llm",
		"--preset", "vllm", "--base-url", "openai-chat="+provider.URL+"/v1", "--key-stdin")
	add.ExpectExitCode(0)
	noKey(add)
	require.Contains(t, add.Stdout(), "Added model connection local-llm.")

	for _, read := range []struct {
		args []string
		want []string
	}{
		{[]string{"connection", "show", "local-llm"}, []string{"Preset:", "vllm", provider.URL + " (bearer)", "Key:", "set at"}},
		{[]string{"connection", "list"}, []string{"local-llm", "openai-chat=" + provider.URL, "every model"}},
	} {
		result := dagu.RunWithEnv(env, read.args...)
		result.ExpectExitCode(0)
		noKey(result)
		for _, want := range read.want {
			require.Contains(t, result.Stdout(), want, read.args)
		}
	}

	test := dagu.RunWithEnv(env, "connection", "test", "local-llm")
	test.ExpectExitCode(0)
	noKey(test)
	require.Contains(t, test.Stdout(), "ok")
	require.Contains(t, readKeys(), "/v1/models Bearer "+firstKey)

	resp, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/api/v1/connections/local-llm/models", port))
	require.NoError(t, err)
	body, err := io.ReadAll(resp.Body)
	require.NoError(t, resp.Body.Close())
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode, string(body))
	require.Contains(t, string(body), `"id":"llama-4"`)

	rotate := dagu.RunWithStdin(env, strings.NewReader(rotatedKey+"\n"), "connection", "rotate", "local-llm", "--key-stdin")
	rotate.ExpectExitCode(0)
	noKey(rotate)
	require.Contains(t, rotate.Stdout(), "Replaced the key of connection local-llm.")

	ctx := context.Background()
	conn, err := store.Get(ctx, connection.Key{Workspace: secret.GlobalWorkspace, Name: "local-llm"})
	require.NoError(t, err)
	state, err := store.TokenState(ctx, conn)
	require.NoError(t, err)
	require.NotNil(t, state.ModelCredential)
	require.Equal(t, rotatedKey, state.ModelCredential.Key)
	// The rotation reads the models again with the new key.
	require.Eventually(t, func() bool {
		return slices.Contains(readKeys(), "/v1/models Bearer "+rotatedKey)
	}, harness.WaitTimeout(t), 20*time.Millisecond)
}

func waitForListener(t *testing.T, process *harness.Process, address string) {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for time.Now().Before(deadline) {
		select {
		case <-process.Done():
			t.Fatalf("server exited during startup: %s", process.FailureOutput())
		default:
		}
		if conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond); err == nil {
			require.NoError(t, conn.Close())
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("server did not listen on %s", address)
}
