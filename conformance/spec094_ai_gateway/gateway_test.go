// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package spec094_ai_gateway holds black-box conformance tests for the model
// gateway of a local run.
package spec094_ai_gateway_test

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v3/conformance/harness"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/cmn/fileutil"
	"github.com/dagucloud/dagu/v3/internal/connection"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis/file"
)

const modelKey = "sk-ant-conformance-gateway-key"

// provider is a fake provider that records the key of each request, in
// x-api-key or as a bearer key, and answers with status, with answer, or
// with a stream whose text echoes the key.
type provider struct {
	status int
	answer http.HandlerFunc

	mu   sync.Mutex
	keys []string
}

func (p *provider) start(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(p.serve))
	t.Cleanup(srv.Close)
	return srv.URL
}

func (p *provider) serve(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("X-Api-Key")
	if bearer, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer "); ok {
		key = bearer
	}
	p.mu.Lock()
	p.keys = append(p.keys, r.Method+" "+r.URL.Path+" "+key)
	p.mu.Unlock()
	if p.status != 0 {
		http.Error(w, `{"type":"error","error":{"type":"authentication_error","message":"invalid x-api-key"}}`, p.status)
		return
	}
	if p.answer != nil {
		p.answer(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	_, _ = io.WriteString(w, "event: content_block_delta\n"+
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"done `+key+`"}}`+"\n\n"+
		"event: message_stop\n"+`data: {"type":"message_stop"}`+"\n\n")
}

func (p *provider) requests() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.keys...)
}

// gatewayHome stores the model connection anthropic-main in the default
// namespace of a new home, connected with its own key and served at baseURL,
// and returns the environment that points dagu at that home with
// connections on, and the connection store.
func gatewayHome(t *testing.T, baseURL string, allowedModels ...string) ([]string, connection.Store, *connection.Connection) {
	t.Helper()
	return modelHome(t, "anthropic-main", map[connection.Protocol]connection.ModelEndpoint{
		connection.ProtocolAnthropicMessages: {BaseURL: baseURL, Auth: connection.AuthXAPIKey},
	}, allowedModels)
}

// modelHome is gatewayHome for the model connection name that serves
// endpoints.
func modelHome(t *testing.T, name string, endpoints map[connection.Protocol]connection.ModelEndpoint, allowedModels []string) ([]string, connection.Store, *connection.Connection) {
	t.Helper()
	home := t.TempDir()
	cfg := &config.Config{Paths: config.PathsConfig{DataDir: filepath.Join(home, "data")}}
	store, err := file.NewServerStores(cfg).ConnectionStore()
	require.NoError(t, err)
	conn := addModelConnection(t, store, namespace.DefaultName, name, modelKey, endpoints, allowedModels)
	env := []string{"DAGU_HOME=" + home, "DAGU_DATA_DIR=" + cfg.Paths.DataDir, "DAGU_EXPERIMENTAL_CONNECTIONS=true"}
	return env, store, conn
}

// addModelConnection stores the model connection name in the namespace ns,
// connected with key and serving endpoints.
func addModelConnection(t *testing.T, store connection.Store, ns, name, key string, endpoints map[connection.Protocol]connection.ModelEndpoint, allowedModels []string) *connection.Connection {
	t.Helper()
	ctx := context.Background()
	conn, err := store.Create(ctx, &connection.Connection{
		Namespace: ns, Name: name, Provider: connection.ProviderModel, Grant: connection.GrantAPIKey,
		Model: &connection.ModelSettings{Preset: "custom", Protocols: connection.ModelProtocols(endpoints), AllowedModels: allowedModels},
	})
	require.NoError(t, err)
	_, err = store.UpdateTokenState(ctx, conn, func(st *connection.TokenState) error {
		st.Status = connection.TokenStatusConnected
		st.ModelCredential = &connection.ModelCredential{Key: key, Endpoints: endpoints}
		return nil
	})
	require.NoError(t, err)
	return conn
}

// expectNoKey fails when a file under one of dirs holds the key.
func expectNoKey(t *testing.T, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		eachFile(t, dir, func(path, text string) {
			require.NotContains(t, text, modelKey, path)
		})
	}
}

// eachFile calls visit with each regular file under dir and its text. It
// passes over a file or folder that a running service removes during the
// walk, and lock files, such as the lock of a worker's certificate, which
// hold nothing and which Windows does not let others read while a running
// service holds the lock.
func eachFile(t *testing.T, dir string, visit func(path, text string)) {
	t.Helper()
	// Windows denies opening a file or folder that another process is
	// removing; fileutil waits until it is gone and then reports it missing.
	entries, err := fileutil.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	require.NoError(t, err)
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		if entry.IsDir() {
			eachFile(t, path, visit)
			continue
		}
		if !entry.Type().IsRegular() || strings.HasSuffix(path, ".flock") || isCertificateLock(path) {
			continue
		}
		data, err := fileutil.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		require.NoError(t, err)
		visit(path, string(data))
	}
}

// isCertificateLock reports whether path is the lock that a worker holds on
// its certificate, in the worker directory of its data directory.
func isCertificateLock(path string) bool {
	return filepath.Base(path) == "lock" && filepath.Base(filepath.Dir(path)) == "worker"
}

// A chat.completion step that names a model connection runs in a local run:
// the provider gets the key from the gateway, and the answer, the output,
// the logs, and the files of the run hold no copy of it (Spec 094 §Local
// Mode, §Answers).
func TestLocalChat(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, fake.start(t))
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env, "start", "chat.yaml")
	result.ExpectExitCode(0)

	require.Equal(t, []string{"POST /v1/messages " + modelKey}, fake.requests())
	dagu.ExpectTextFileContent("answer.txt", "done "+strings.Repeat("*", len(modelKey))+"\n")
	require.NotContains(t, result.Stdout()+result.Stderr(), modelKey)
	expectNoKey(t, dagu.ProjectPath("."), strings.TrimPrefix(env[0], "DAGU_HOME="))
}

// A request whose model is not in allowed_models fails the step with
// model_not_allowed, and the provider gets no request (Spec 094 §Allowed
// Requests).
func TestAllowedModels(t *testing.T) {
	t.Parallel()
	fake := &provider{}
	env, _, _ := gatewayHome(t, fake.start(t), "claude-opus-4-6")
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env, "start", "chat.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(),
		`connection "anthropic-main": model_not_allowed: model "claude-sonnet-4-6" is not in allowed_models of connection "anthropic-main"`)
	require.Empty(t, fake.requests())
}

// A 401 of the provider fails the step with key_rejected and turns the
// connection to needs_reconnect, so the next request gets no key (Spec 094
// §Answers, Spec 093 §Connection Status).
func TestKeyRejected(t *testing.T) {
	t.Parallel()
	fake := &provider{status: http.StatusUnauthorized}
	env, store, conn := gatewayHome(t, fake.start(t))
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env, "start", "chat.yaml")
	result.ExpectNonZeroExitCode()
	require.Contains(t, result.Stdout()+result.Stderr(),
		`connection "anthropic-main": key_rejected: the provider rejected the key; a manager can rotate it on the Connections page`)
	require.NotContains(t, result.Stdout()+result.Stderr(), modelKey)

	state, err := store.TokenState(context.Background(), conn)
	require.NoError(t, err)
	require.Equal(t, connection.TokenStatusNeedsReconnect, state.Status)
	require.Len(t, fake.requests(), 1, "a rejected key is not sent again")
}
