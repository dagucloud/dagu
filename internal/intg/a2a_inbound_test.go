// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

//go:build !windows

package intg_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v3/api/v1"
	"github.com/dagucloud/dagu/v3/internal/a2ainbound"
	"github.com/dagucloud/dagu/v3/internal/cmn/config"
	"github.com/dagucloud/dagu/v3/internal/intake"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/license"
	"github.com/dagucloud/dagu/v3/internal/namespace"
	"github.com/dagucloud/dagu/v3/internal/persis"
	persisfile "github.com/dagucloud/dagu/v3/internal/persis/file"
	"github.com/dagucloud/dagu/v3/internal/persis/file/namespaceregistry"
	"github.com/dagucloud/dagu/v3/internal/service/frontend"
	apiv1 "github.com/dagucloud/dagu/v3/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v3/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const a2aDAGSpec = `params:
  - name: PROMPT
    type: string
outputs:
  answer: ${say.outputs.answer}
  context: ${say.outputs.context}
steps:
  - id: say
    env:
      - CONTEXT_REF=${context.a2a.context_id}
    run: |
      printf 'answer=%s\n' "$PROMPT" >> "$DAGU_OUTPUT_FILE"
      printf 'context=%s|%s\n' "$DAGU_A2A_CONTEXT_ID" "$CONTEXT_REF" >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: answer
      - name: context
`

const a2aFailingSpec = `params:
  - name: PROMPT
    type: string
steps:
  - name: boom
    run: echo "secret-internal-detail" >&2; exit 3
`

type a2aEnv struct {
	server test.Server
	admin  string
	dir    string
	// admission admits runs until a test closes it.
	admission *intake.Gate
}

type a2aKey struct {
	secret string
	id     string
	// account is the ID of a service-account key's account.
	account string
}

func newA2AEnv(t *testing.T, enabled bool, opts ...test.HelperOption) *a2aEnv {
	t.Helper()
	admission := new(intake.Gate)
	server := test.SetupServer(t, append([]test.HelperOption{
		test.WithConfigMutator(func(cfg *config.Config) {
			cfg.Server.Auth.Mode = config.AuthModeBuiltin
			cfg.Server.Auth.Builtin.Token.Secret = "jwt-secret-key"
			cfg.Server.Auth.Builtin.Token.TTL = 24 * time.Hour
			cfg.Server.Audit.Enabled = true
			cfg.Server.PublicURL = "http://dagu.example.test"
			cfg.Server.A2A = config.A2AConfig{Enabled: enabled, MaxWait: 2 * time.Second}
			cfg.Paths.A2ADir = filepath.Join(cfg.Paths.DAGsDir, "a2a")
		}),
		test.WithServerOptions(
			frontend.WithLicenseManager(license.NewTestManager(license.FeatureRBAC, license.FeatureAudit)),
			frontend.WithAPIOption(apiv1.WithAdmission(admission)),
		),
	}, opts...)...)
	server.Client().Post("/api/v1/auth/setup", api.SetupRequest{Username: "admin", Password: "adminpass"}).
		ExpectStatus(http.StatusOK).Send(t)
	resp := server.Client().Post("/api/v1/auth/login", api.LoginRequest{Username: "admin", Password: "adminpass"}).
		ExpectStatus(http.StatusOK).Send(t)
	var login api.LoginResponse
	resp.Unmarshal(t, &login)

	env := &a2aEnv{server: server, admin: login.Token, dir: server.Config.Paths.A2ADir, admission: admission}
	require.NoError(t, os.MkdirAll(env.dir, 0o750))
	env.writeDAG(t, "hello", a2aDAGSpec)
	env.writeDAG(t, "boom", a2aFailingSpec)
	env.publish(t, "hello", "dag: hello\ntext_param: PROMPT\n")
	return env
}

// newA2ANamespacesEnv is newA2AEnv with the named namespaces registered before
// the server starts. Each namespace has the default namespace's DAGs and its
// agent hello in its own folders.
func newA2ANamespacesEnv(t *testing.T, namespaces ...string) *a2aEnv {
	t.Helper()
	env := newA2AEnv(t, true,
		test.WithBeforeServe(func(h test.Helper) {
			registry := namespaceregistry.New(h.Config.Paths.DataDir)
			for _, name := range namespaces {
				require.NoError(t, os.MkdirAll(filepath.Join(h.Config.Paths.NamespacesDir, name, "a2a"), 0o750))
				_, err := registry.Create(context.Background(), namespace.CreateInput{Name: name})
				require.NoError(t, err)
			}
		}))
	for _, name := range namespaces {
		dir := filepath.Join(env.server.Config.Paths.NamespacesDir, name)
		env.writeDAGTo(t, dir, "hello", a2aDAGSpec)
		env.publishTo(t, filepath.Join(dir, "a2a"), "hello", "dag: hello\ntext_param: PROMPT\n")
	}
	return env
}

func (e *a2aEnv) writeDAG(t *testing.T, name, spec string) {
	t.Helper()
	e.writeDAGTo(t, e.server.Config.Paths.DAGsDir, name, spec)
}

// writeDAGTo writes the DAG file of name in the DAG directory dir.
func (e *a2aEnv) writeDAGTo(t *testing.T, dir, name, spec string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, name+".yaml"), []byte(spec), 0o600))
}

func (e *a2aEnv) publish(t *testing.T, id, body string) {
	t.Helper()
	e.publishTo(t, e.dir, id, body)
}

// publishTo writes the publishing file of id in the publishing folder dir.
func (e *a2aEnv) publishTo(t *testing.T, dir, id, body string) {
	t.Helper()
	path := filepath.Join(dir, id+".yaml")
	require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	// Distinguish the edit from the cached parse of the previous content.
	old := time.Now().Add(-time.Minute)
	require.NoError(t, os.Chtimes(path, old, old))
}

func (e *a2aEnv) user(t *testing.T, name string, role api.UserRole) string {
	t.Helper()
	resp := e.server.Client().Post("/api/v1/users", api.CreateUserRequest{Username: name, Password: "password123", Role: new(role)}).
		WithBearerToken(e.admin).ExpectStatus(http.StatusCreated).Send(t)
	var body api.UserResponse
	resp.Unmarshal(t, &body)
	return body.User.Id
}

func (e *a2aEnv) key(t *testing.T, name string, role api.UserRole, ownerID string, surfaces ...api.CreateAPIKeyRequestAllowedSurfaces) a2aKey {
	t.Helper()
	req := api.CreateAPIKeyRequest{
		Name: name, Role: new(role), AllowedSurfaces: surfaces,
		AttributionClass: api.CreateAPIKeyRequestAttributionClassServiceAccount,
	}
	if ownerID != "" {
		req.AttributionClass = api.CreateAPIKeyRequestAttributionClassUserOwned
		req.OwnerUserId = &ownerID
	} else {
		req.ServiceAccountName = &name
	}
	resp := e.server.Client().Post("/api/v1/api-keys", req).WithBearerToken(e.admin).ExpectStatus(http.StatusCreated).Send(t)
	var body api.CreateAPIKeyResponse
	resp.Unmarshal(t, &body)
	return a2aKey{secret: body.Key, id: body.ApiKey.Id, account: deref(body.ApiKey.ServiceAccountId)}
}

func (e *a2aEnv) get(t *testing.T, path, token string, status int) *test.Response {
	t.Helper()
	req := e.server.Client().Get(path).ExpectStatus(status)
	if token != "" {
		req = req.WithBearerToken(token)
	}
	return req.Send(t)
}

// waitState polls GetTask in the test goroutine until the task has the state,
// and returns it. A JSON-RPC error or a timeout fails the test at once.
func (e *a2aEnv) waitState(t *testing.T, agent string, key a2aKey, id, state string) a2aTask {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for {
		task := taskFrom(t, e.rpc(t, agent, key.secret, "GetTask", map[string]any{"id": id}))
		if task.Status.State == state {
			return task
		}
		require.True(t, time.Now().Before(deadline), "task %s stayed %s, want %s", id, task.Status.State, state)
		time.Sleep(200 * time.Millisecond)
	}
}

// postRPC sends a JSON-RPC call to the agent over the server's listener.
func (e *a2aEnv) postRPC(token, agent, method string, params any) (*http.Response, error) {
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	url := fmt.Sprintf("http://%s:%d/a2a/agents/%s", e.server.Config.Server.Host, e.server.Config.Server.Port, agent)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	return http.DefaultClient.Do(req)
}

// rpcRaw is rpc without test assertions, for use off the test goroutine.
func (e *a2aEnv) rpcRaw(token, agent, method string, params any) ([]byte, error) {
	resp, err := e.postRPC(token, agent, method, params)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

type a2aReply struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (e *a2aEnv) rpc(t *testing.T, agent, token, method string, params any) a2aReply {
	t.Helper()
	req := e.server.Client().Post("/a2a/agents/"+agent, map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}).
		WithHeader("A2A-Version", "1.0").ExpectStatus(http.StatusOK)
	if token != "" {
		req = req.WithBearerToken(token)
	}
	var out a2aReply
	req.Send(t).Unmarshal(t, &out)
	return out
}

func a2aMessage(id string, data map[string]any, extra map[string]any) map[string]any {
	msg := map[string]any{"messageId": id, "role": "ROLE_USER", "parts": []any{map[string]any{"data": data, "mediaType": "application/json"}}}
	maps.Copy(msg, extra)
	return map[string]any{"message": msg, "configuration": map[string]any{"returnImmediately": true}}
}

type a2aTask struct {
	ID        string `json:"id"`
	ContextID string `json:"contextId"`
	Status    struct {
		State   string          `json:"state"`
		Message json.RawMessage `json:"message"`
	} `json:"status"`
	Artifacts []struct {
		ArtifactID string `json:"artifactId"`
		Parts      []struct {
			Data      json.RawMessage `json:"data"`
			Text      string          `json:"text"`
			MediaType string          `json:"mediaType"`
		} `json:"parts"`
	} `json:"artifacts"`
}

func taskFrom(t *testing.T, r a2aReply) a2aTask {
	t.Helper()
	require.Nil(t, r.Error, "unexpected JSON-RPC error %+v", r.Error)
	var wrapped struct {
		Task a2aTask `json:"task"`
	}
	require.NoError(t, json.Unmarshal(r.Result, &wrapped))
	if wrapped.Task.ID != "" {
		return wrapped.Task
	}
	var task a2aTask
	require.NoError(t, json.Unmarshal(r.Result, &task))
	return task
}

func requireRPCError(t *testing.T, r a2aReply, code int) {
	t.Helper()
	require.NotNil(t, r.Error, "expected JSON-RPC error %d, got result %s", code, r.Result)
	assert.Equal(t, code, r.Error.Code)
}

const (
	codeInvalidParams  = -32602
	codeTaskNotFound   = -32001
	codeNotCancelable  = -32002
	codeUnsupportedOps = -32004
)

func TestA2ADisabledRoutesReturn404(t *testing.T) {
	env := newA2AEnv(t, false)
	resp := env.get(t, "/a2a/agents/hello/.well-known/agent-card.json", "", http.StatusNotFound)
	assert.NotContains(t, resp.Body, "<html")
	env.server.Client().Post("/a2a/agents/hello", map[string]any{}).ExpectStatus(http.StatusNotFound).Send(t)
}

func TestA2AAuthentication(t *testing.T) {
	env := newA2AEnv(t, true)
	card := "/a2a/agents/hello/.well-known/agent-card.json"
	a2aKey := env.key(t, "agent", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	legacy := env.key(t, "legacy", api.UserRoleAdmin, "", api.CreateAPIKeyRequestAllowedSurfacesRestApi, api.CreateAPIKeyRequestAllowedSurfacesMcp)

	env.get(t, card, "", http.StatusUnauthorized)
	env.get(t, card, "dagu_invalid", http.StatusUnauthorized)
	env.get(t, card, legacy.secret, http.StatusUnauthorized)
	env.get(t, card, env.admin, http.StatusUnauthorized)
	env.server.Client().Get(card).WithBasicAuth("admin", "adminpass").ExpectStatus(http.StatusUnauthorized).Send(t)
	env.server.Client().Post("/a2a/agents/hello", map[string]any{}).ExpectStatus(http.StatusUnauthorized).Send(t)
	env.server.Client().Post("/a2a/agents/hello", map[string]any{}).WithBearerToken(legacy.secret).ExpectStatus(http.StatusUnauthorized).Send(t)

	// Each refusal leaves the audit entry REST leaves for its own, marked as
	// an A2A request, with the key when it was valid.
	type denial struct{ action, reason, credential, keyID, path string }
	var logs api.AuditLogsResponse
	env.get(t, "/api/v1/audit?perPage=200", env.admin, http.StatusOK).Unmarshal(t, &logs)
	var denials []denial
	for _, entry := range logs.Entries {
		if deref(entry.Source) != "a2a" {
			continue
		}
		assert.Equal(t, "a2a", deref(entry.Surface))
		assert.Equal(t, "a2a_request", deref(entry.ResourceType))
		assert.Equal(t, "denied", deref(entry.Result))
		assert.NotEmpty(t, deref(entry.IpAddress), "refusal %s has no client IP", entry.Action)
		var details struct {
			Reason string `json:"denial_reason"`
		}
		require.NoError(t, json.Unmarshal([]byte(deref(entry.Details)), &details))
		denials = append(denials, denial{entry.Action, details.Reason, deref(entry.CredentialType), deref(entry.CredentialId), deref(entry.ResourceId)})
	}
	rpcPath := "/a2a/agents/hello"
	assert.ElementsMatch(t, []denial{
		{"auth_request_denied", "missing_credentials", "none", "", card},
		{"api_key_request_denied", "auth_failed", "api_key", "", card},
		{"api_key_request_denied", "api_key_surface_denied", "api_key", legacy.id, card},
		{"auth_request_denied", "auth_failed", "jwt", "", card},
		{"auth_request_denied", "auth_failed", "basic", "", card},
		{"auth_request_denied", "missing_credentials", "none", "", rpcPath},
		{"api_key_request_denied", "api_key_surface_denied", "api_key", legacy.id, rpcPath},
	}, denials)

	var got struct {
		Version             string `json:"version"`
		SupportedInterfaces []struct {
			URL string `json:"url"`
		} `json:"supportedInterfaces"`
	}
	env.get(t, card, a2aKey.secret, http.StatusOK).Unmarshal(t, &got)
	assert.Equal(t, "http://dagu.example.test/a2a/agents/default/hello", got.SupportedInterfaces[0].URL)
	assert.NotEmpty(t, got.Version)
	env.get(t, "/a2a/agents/nope/.well-known/agent-card.json", a2aKey.secret, http.StatusNotFound)

	// The A2A surface does not open REST, and REST keys keep working.
	env.get(t, "/api/v1/dags", a2aKey.secret, http.StatusForbidden)
	env.get(t, "/api/v1/dags", legacy.secret, http.StatusOK)

	viewer := env.key(t, "viewer", api.UserRoleViewer, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	env.get(t, card, viewer.secret, http.StatusNotFound)
	env.server.Client().Post("/a2a/agents/hello", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "SendMessage", "params": map[string]any{}}).
		WithBearerToken(viewer.secret).ExpectStatus(http.StatusNotFound).Send(t)
}

func TestA2ATaskLifecycle(t *testing.T) {
	env := newA2AEnv(t, true)
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	bob := env.key(t, "bob", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)

	send := func(id string, data map[string]any, extra map[string]any) a2aReply {
		return env.rpc(t, "hello", alice.secret, "SendMessage", a2aMessage(id, data, extra))
	}

	first := taskFrom(t, send("m1", map[string]any{"PROMPT": "hi"}, map[string]any{"contextId": "ctx-1"}))
	assert.Equal(t, "TASK_STATE_SUBMITTED", first.Status.State)
	assert.Equal(t, "ctx-1", first.ContextID)

	// A replay, with the same params, finds the same run and starts no other.
	again := taskFrom(t, send("m1", map[string]any{"PROMPT": "hi"}, map[string]any{"contextId": "ctx-1"}))
	assert.Equal(t, first.ID, again.ID)
	items, err := env.server.QueueStore.List(env.server.Context, "hello")
	require.NoError(t, err)
	assert.Len(t, items, 1)

	requireRPCError(t, send("m1", map[string]any{"PROMPT": "other"}, nil), codeInvalidParams)
	requireRPCError(t, send("m3", map[string]any{"NOPE": "x"}, nil), codeInvalidParams)
	cont := send("m4", map[string]any{"PROMPT": "x"}, map[string]any{"taskId": first.ID})
	requireRPCError(t, cont, codeUnsupportedOps)
	items, err = env.server.QueueStore.List(env.server.Context, "hello")
	require.NoError(t, err)
	assert.Len(t, items, 1, "invalid and unsupported messages start no run")

	// The run is an ordinary, a2a-attributed, non-retryable run.
	ref := ir.NewDAGRunRef("hello", first.ID)
	status, err := env.server.DAGRunMgr.GetSavedStatus(env.server.Context, ref)
	require.NoError(t, err)
	assert.Equal(t, ir.TriggerTypeA2A, status.TriggerType)
	assert.True(t, status.RetryDisabled)
	require.NotNil(t, status.TriggerSubject)
	assert.Equal(t, "service_account", status.TriggerSubject.Type)
	assert.Equal(t, "ctx-1", status.A2AContextID)

	// Other subjects cannot see or cancel it.
	requireRPCError(t, env.rpc(t, "hello", bob.secret, "GetTask", map[string]any{"id": first.ID}), codeTaskNotFound)
	requireRPCError(t, env.rpc(t, "hello", bob.secret, "CancelTask", map[string]any{"id": first.ID}), codeTaskNotFound)

	test.ProcessQueuedInlineRun(t, env.server, "hello")
	env.waitState(t, "hello", alice, first.ID, "TASK_STATE_COMPLETED")

	done := taskFrom(t, env.rpc(t, "hello", alice.secret, "GetTask", map[string]any{"id": first.ID}))
	require.Len(t, done.Artifacts, 1)
	assert.Equal(t, "outputs", done.Artifacts[0].ArtifactID)
	// The step reads the task's contextId from its environment and from
	// ${context.a2a.context_id}.
	assert.JSONEq(t, `{"answer":"hi","context":"ctx-1|ctx-1"}`, string(done.Artifacts[0].Parts[0].Data))
	assert.Equal(t, "ctx-1", done.ContextID)

	// A replay after the run ended, as a client retrying a lost answer sends,
	// answers with the finished task and queues nothing.
	replayed := taskFrom(t, send("m1", map[string]any{"PROMPT": "hi"}, map[string]any{"contextId": "ctx-1"}))
	assert.Equal(t, first.ID, replayed.ID)
	assert.Equal(t, "TASK_STATE_COMPLETED", replayed.Status.State)
	items, err = env.server.QueueStore.List(env.server.Context, "hello")
	require.NoError(t, err)
	assert.Empty(t, items)

	// The persisted attributes survive the run's own status writes.
	status, err = env.server.DAGRunMgr.GetSavedStatus(env.server.Context, ref)
	require.NoError(t, err)
	assert.Equal(t, ir.Succeeded, status.Status)
	assert.True(t, status.RetryDisabled)
	assert.Equal(t, "ctx-1", status.A2AContextID)
	require.NotNil(t, status.TriggerSubject)

	// A terminal run cannot be canceled, and no surface retries it.
	requireRPCError(t, env.rpc(t, "hello", alice.secret, "CancelTask", map[string]any{"id": first.ID}), codeNotCancelable)
	env.server.Client().Post(fmt.Sprintf("/api/v1/dag-runs/hello/%s/retry", first.ID), api.RetryDAGRunJSONRequestBody{DagRunId: first.ID}).
		WithBearerToken(env.admin).ExpectStatus(http.StatusConflict).Send(t)

	// Submission and cancellation are audited with the agent, run, and subject,
	// and never with the credential or the message content.
	audit := env.get(t, "/api/v1/audit?perPage=200", env.admin, http.StatusOK).Body
	assert.Contains(t, audit, "a2a_send_message")
	assert.Contains(t, audit, first.ID)
	assert.NotContains(t, audit, alice.secret)
	assert.NotContains(t, audit, `"PROMPT"`)

	for _, method := range []string{"ListTasks", "GetExtendedAgentCard", "CreateTaskPushNotificationConfig"} {
		requireRPCError(t, env.rpc(t, "hello", alice.secret, method, map[string]any{}), codeUnsupportedOps)
	}
}

// The audit entries of a message and of its cancellation name the default
// namespace, as the entries of the REST routes do.
func TestA2AAuditNamesNamespace(t *testing.T) {
	env := newA2AEnv(t, true)
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	task := taskFrom(t, env.rpc(t, "hello", alice.secret, "SendMessage", a2aMessage("p1", map[string]any{"PROMPT": "x"}, nil)))
	taskFrom(t, env.rpc(t, "hello", alice.secret, "CancelTask", map[string]any{"id": task.ID}))

	var logs api.AuditLogsResponse
	env.get(t, "/api/v1/audit?perPage=200", env.admin, http.StatusOK).Unmarshal(t, &logs)
	namespaces := map[string]string{}
	for _, entry := range logs.Entries {
		if deref(entry.Source) == "a2a" {
			namespaces[entry.Action] = deref(entry.Namespace)
		}
	}
	assert.Equal(t, map[string]string{
		"a2a_send_message": namespace.DefaultName,
		"a2a_cancel_task":  namespace.DefaultName,
		"dag_dequeue":      namespace.DefaultName,
	}, namespaces)
}

// namespaceKey creates an a2a key of a new service account whose only roles
// are operator grants on the named namespaces.
func (e *a2aEnv) namespaceKey(t *testing.T, name string, namespaces ...string) a2aKey {
	t.Helper()
	grants := make([]api.NamespaceGrant, 0, len(namespaces))
	for _, p := range namespaces {
		grants = append(grants, api.NamespaceGrant{Namespace: p, Role: api.UserRoleOperator})
	}
	req := api.CreateAPIKeyRequest{
		Name: name, AllowedSurfaces: []api.CreateAPIKeyRequestAllowedSurfaces{api.CreateAPIKeyRequestAllowedSurfacesA2a},
		AttributionClass: api.CreateAPIKeyRequestAttributionClassServiceAccount, ServiceAccountName: &name,
		NamespaceGrants: &grants,
	}
	resp := e.server.Client().Post("/api/v1/api-keys", req).WithBearerToken(e.admin).ExpectStatus(http.StatusCreated).Send(t)
	var body api.CreateAPIKeyResponse
	resp.Unmarshal(t, &body)
	return a2aKey{secret: body.Key, id: body.ApiKey.Id, account: deref(body.ApiKey.ServiceAccountId)}
}

// cardURL returns the JSON-RPC URL that the Agent Card at path names.
func (e *a2aEnv) cardURL(t *testing.T, path, token string) string {
	t.Helper()
	var card struct {
		SupportedInterfaces []struct {
			URL string `json:"url"`
		} `json:"supportedInterfaces"`
	}
	e.get(t, path, token, http.StatusOK).Unmarshal(t, &card)
	require.Len(t, card.SupportedInterfaces, 1)
	return card.SupportedInterfaces[0].URL
}

// An agent published in a namespace's own folder is served at the namespace's
// URLs, and the run it starts belongs to that namespace.
func TestA2ANamespaceAgentRunsInItsNamespace(t *testing.T) {
	env := newA2ANamespacesEnv(t, "billing")
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)

	assert.Equal(t, "http://dagu.example.test/a2a/agents/billing/hello",
		env.cardURL(t, "/a2a/agents/billing/hello/.well-known/agent-card.json", alice.secret))
	task := taskFrom(t, env.rpc(t, "billing/hello", alice.secret, "SendMessage", a2aMessage("b1", map[string]any{"PROMPT": "x"}, nil)))

	var run api.GetDAGRunDetails200JSONResponse
	env.get(t, "/api/v1/dag-runs/hello/"+task.ID+"?namespace=billing", env.admin, http.StatusOK).Unmarshal(t, &run)
	require.NotNil(t, run.DagRunDetails.TriggerType)
	assert.Equal(t, api.TriggerTypeA2a, *run.DagRunDetails.TriggerType)
	env.get(t, "/api/v1/dag-runs/hello/"+task.ID, env.admin, http.StatusNotFound)
	got := taskFrom(t, env.rpc(t, "Billing/hello", alice.secret, "GetTask", map[string]any{"id": task.ID}))
	assert.Equal(t, task.ID, got.ID)
}

// One agent ID in two namespaces names two agents. The same message to each
// starts a run in each namespace, and each task is found only through its own
// namespace's agent. The path that names no namespace reaches the default
// namespace's agent, whose card names the default namespace.
func TestA2ASameAgentIDInTwoNamespaces(t *testing.T) {
	env := newA2ANamespacesEnv(t, "billing")
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	assert.Equal(t, "http://dagu.example.test/a2a/agents/default/hello",
		env.cardURL(t, "/a2a/agents/hello/.well-known/agent-card.json", alice.secret))

	message := a2aMessage("same", map[string]any{"PROMPT": "x"}, nil)
	inDefault := taskFrom(t, env.rpc(t, "hello", alice.secret, "SendMessage", message))
	inBilling := taskFrom(t, env.rpc(t, "billing/hello", alice.secret, "SendMessage", message))
	// The run ID derives from the subject and the message, so each namespace
	// holds a run of that ID.
	require.Equal(t, inDefault.ID, inBilling.ID)
	env.get(t, "/api/v1/dag-runs/hello/"+inDefault.ID, env.admin, http.StatusOK)
	env.get(t, "/api/v1/dag-runs/hello/"+inBilling.ID+"?namespace=billing", env.admin, http.StatusOK)

	canceled := taskFrom(t, env.rpc(t, "billing/hello", alice.secret, "CancelTask", map[string]any{"id": inBilling.ID}))
	assert.Equal(t, "TASK_STATE_CANCELED", canceled.Status.State)
	kept := taskFrom(t, env.rpc(t, "default/hello", alice.secret, "GetTask", map[string]any{"id": inDefault.ID}))
	assert.Equal(t, "TASK_STATE_SUBMITTED", kept.Status.State, "the default namespace's task is another task")
}

// A caller reaches only the agents of the namespaces it can see. A namespace it
// cannot see answers 404 on every path, as an unknown agent does, and the AI
// Catalog lists the agents of the namespaces it can see, by namespace.
func TestA2ANamespaceAccess(t *testing.T) {
	env := newA2ANamespacesEnv(t, "billing")
	operator := env.key(t, "op", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	billing := env.namespaceKey(t, "billing-runner", "billing")
	card := func(namespace string) string {
		return "http://dagu.example.test/a2a/agents/" + namespace + "/hello/.well-known/agent-card.json"
	}

	assert.Equal(t, []string{card("billing"), card("default")}, catalogURLs(t, env, operator.secret))
	assert.Equal(t, []string{card("billing")}, catalogURLs(t, env, billing.secret))

	task := taskFrom(t, env.rpc(t, "hello", operator.secret, "SendMessage", a2aMessage("h1", map[string]any{"PROMPT": "x"}, nil)))
	for _, path := range []string{"/a2a/agents/hello", "/a2a/agents/default/hello", "/a2a/agents/nowhere/hello"} {
		env.get(t, path+"/.well-known/agent-card.json", billing.secret, http.StatusNotFound)
		env.server.Client().Post(path, map[string]any{"jsonrpc": "2.0", "id": 1, "method": "GetTask", "params": map[string]any{"id": task.ID}}).
			WithBearerToken(billing.secret).ExpectStatus(http.StatusNotFound).Send(t)
	}
	taskFrom(t, env.rpc(t, "billing/hello", billing.secret, "SendMessage", a2aMessage("h2", map[string]any{"PROMPT": "x"}, nil)))
}

func TestA2ACancelQueuedRunStaysReadable(t *testing.T) {
	env := newA2AEnv(t, true)
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	task := taskFrom(t, env.rpc(t, "hello", alice.secret, "SendMessage", a2aMessage("q1", map[string]any{"PROMPT": "x"}, nil)))

	canceled := taskFrom(t, env.rpc(t, "hello", alice.secret, "CancelTask", map[string]any{"id": task.ID}))
	assert.Equal(t, "TASK_STATE_CANCELED", canceled.Status.State)
	read := taskFrom(t, env.rpc(t, "hello", alice.secret, "GetTask", map[string]any{"id": task.ID}))
	assert.Equal(t, "TASK_STATE_CANCELED", read.Status.State)
	assert.Empty(t, read.Artifacts)

	replay := taskFrom(t, env.rpc(t, "hello", alice.secret, "SendMessage", a2aMessage("q1", map[string]any{"PROMPT": "x"}, nil)))
	assert.Equal(t, task.ID, replay.ID)
	assert.Equal(t, "TASK_STATE_CANCELED", replay.Status.State)
	requireRPCError(t, env.rpc(t, "hello", alice.secret, "CancelTask", map[string]any{"id": task.ID}), codeNotCancelable)
}

func TestA2AOwnershipDoesNotBypassPermissions(t *testing.T) {
	env := newA2AEnv(t, true)
	owner := env.user(t, "dev", api.UserRoleOperator)
	write := env.key(t, "dev-operator", api.UserRoleOperator, owner, api.CreateAPIKeyRequestAllowedSurfacesA2a)
	read := env.key(t, "dev-viewer", api.UserRoleViewer, owner, api.CreateAPIKeyRequestAllowedSurfacesA2a)

	task := taskFrom(t, env.rpc(t, "hello", write.secret, "SendMessage", a2aMessage("o1", map[string]any{"PROMPT": "x"}, nil)))
	// The same user, with a key that can only read, reads but cannot cancel.
	got := taskFrom(t, env.rpc(t, "hello", read.secret, "GetTask", map[string]any{"id": task.ID}))
	assert.Equal(t, task.ID, got.ID)
	requireRPCError(t, env.rpc(t, "hello", read.secret, "CancelTask", map[string]any{"id": task.ID}), codeTaskNotFound)
	// A new key of the same user keeps access to the task.
	rotated := env.key(t, "dev-operator-2", api.UserRoleOperator, owner, api.CreateAPIKeyRequestAllowedSurfacesA2a)
	taskFrom(t, env.rpc(t, "hello", rotated.secret, "CancelTask", map[string]any{"id": task.ID}))
}

// Every key of a service account runs as the account: a task created with
// one key is read and canceled with another, with the account's access, and
// its run records the account.
func TestA2AKeysOfOneAccountShareTasks(t *testing.T) {
	env := newA2AEnv(t, true)
	first := env.key(t, "ci-1", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	second := env.key(t, "ci-2", api.UserRoleViewer, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	// The second key becomes a key of the first key's account. Its own copy
	// of the access, viewer, does not count.
	keys, err := persisfile.NewServerStores(env.server.Config).APIKeyStore()
	require.NoError(t, err)
	key, err := keys.GetByID(env.server.Context, second.id)
	require.NoError(t, err)
	key.ServiceAccountID = first.account
	require.NoError(t, keys.Update(env.server.Context, key))

	task := taskFrom(t, env.rpc(t, "hello", first.secret, "SendMessage", a2aMessage("s1", map[string]any{"PROMPT": "x"}, nil)))
	status, err := env.server.DAGRunMgr.GetSavedStatus(env.server.Context, ir.NewDAGRunRef("hello", task.ID))
	require.NoError(t, err)
	require.NotNil(t, status.TriggerSubject)
	assert.Equal(t, first.account, status.TriggerSubject.ID)
	// A message without a contextId records the run ID as one, so every
	// attempt of the run, a resume after a person acts included, reads it.
	assert.Equal(t, task.ID, status.A2AContextID)
	require.Regexp(t, "^[0-9a-f]{64}$", status.A2AContextKey)

	followup := taskFrom(t, env.rpc(t, "hello", second.secret, "SendMessage", a2aMessage("s2", map[string]any{"PROMPT": "y"}, map[string]any{"contextId": task.ContextID})))
	require.NotEqual(t, task.ID, followup.ID)
	followupStatus, err := env.server.DAGRunMgr.GetSavedStatus(env.server.Context, ir.NewDAGRunRef("hello", followup.ID))
	require.NoError(t, err)
	assert.Equal(t, status.A2AContextKey, followupStatus.A2AContextKey)

	got := taskFrom(t, env.rpc(t, "hello", second.secret, "GetTask", map[string]any{"id": task.ID}))
	assert.Equal(t, task.ID, got.ID)
	canceled := taskFrom(t, env.rpc(t, "hello", second.secret, "CancelTask", map[string]any{"id": task.ID}))
	assert.Equal(t, "TASK_STATE_CANCELED", canceled.Status.State)
}

func TestA2AFailedTaskExposesNothing(t *testing.T) {
	env := newA2AEnv(t, true)
	env.publish(t, "boom", "dag: boom\n")
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	task := taskFrom(t, env.rpc(t, "boom", alice.secret, "SendMessage", a2aMessage("f1", map[string]any{"PROMPT": "x"}, nil)))
	test.ProcessQueuedInlineRun(t, env.server, "boom")

	got := env.waitState(t, "boom", alice, task.ID, "TASK_STATE_FAILED")
	assert.Empty(t, got.Artifacts)
	// The raw answer, metadata included, holds nothing of the failure.
	raw := string(env.rpc(t, "boom", alice.secret, "GetTask", map[string]any{"id": task.ID}).Result)
	assert.NotContains(t, raw, "secret-internal-detail")
	assert.NotContains(t, raw, env.server.Config.Paths.DAGsDir)
	assert.NotContains(t, raw, "metadata")
}

func TestA2ARetirementAndDeletion(t *testing.T) {
	env := newA2AEnv(t, true)
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	task := taskFrom(t, env.rpc(t, "hello", alice.secret, "SendMessage", a2aMessage("r1", map[string]any{"PROMPT": "x"}, nil)))

	env.publish(t, "hello", "dag: hello\ntext_param: PROMPT\nretired: true\n")
	env.get(t, "/a2a/agents/hello/.well-known/agent-card.json", alice.secret, http.StatusNotFound)
	requireRPCError(t, env.rpc(t, "hello", alice.secret, "SendMessage", a2aMessage("r2", map[string]any{"PROMPT": "x"}, nil)), codeUnsupportedOps)
	replay := taskFrom(t, env.rpc(t, "hello", alice.secret, "SendMessage", a2aMessage("r1", map[string]any{"PROMPT": "x"}, nil)))
	assert.Equal(t, task.ID, replay.ID)
	taskFrom(t, env.rpc(t, "hello", alice.secret, "GetTask", map[string]any{"id": task.ID}))

	require.NoError(t, os.Remove(filepath.Join(env.dir, "hello.yaml")))
	env.get(t, "/a2a/agents/hello/.well-known/agent-card.json", alice.secret, http.StatusNotFound)
	env.server.Client().Post("/a2a/agents/hello", map[string]any{"jsonrpc": "2.0", "id": 1, "method": "GetTask", "params": map[string]any{"id": task.ID}}).
		WithBearerToken(alice.secret).ExpectStatus(http.StatusNotFound).Send(t)
	env.get(t, fmt.Sprintf("/api/v1/dag-runs/hello/%s", task.ID), env.admin, http.StatusOK)
}

func TestA2APollKeepsRecursiveDAGListing(t *testing.T) {
	env := newA2AEnv(t, true, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.DAGDiscovery.Recursive = true
	}))
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	message := a2aMessage("r1", map[string]any{"PROMPT": "x"}, nil)
	task := taskFrom(t, env.rpc(t, "hello", alice.secret, "SendMessage", message))
	poll := func() {
		taskFrom(t, env.rpc(t, "hello", alice.secret, "GetTask", map[string]any{"id": task.ID}))
	}
	poll()

	// A scan of the DAG directory writes the index again when it finds a new file.
	indexes, err := filepath.Glob(filepath.Join(env.server.NamespacePaths.OtherStateDir, "cache", "dag-index", "*.index"))
	require.NoError(t, err)
	require.Len(t, indexes, 1)
	readIndex := func() []byte {
		data, err := os.ReadFile(indexes[0])
		require.NoError(t, err)
		return data
	}
	before := readIndex()
	env.writeDAG(t, "unrelated", a2aDAGSpec)
	poll()
	assert.True(t, bytes.Equal(before, readIndex()), "a poll scanned the DAG directory")

	taskFrom(t, env.rpc(t, "hello", alice.secret, "SendMessage", message))
	assert.False(t, bytes.Equal(before, readIndex()), "a message uses a current listing")
}

func TestA2ARequestBodyLimit(t *testing.T) {
	env := newA2AEnv(t, true)
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	big := make([]byte, a2ainbound.MaxBodyBytes+1)
	req, err := http.NewRequest(http.MethodPost,
		fmt.Sprintf("http://%s:%d/a2a/agents/hello", env.server.Config.Server.Host, env.server.Config.Server.Port),
		bytesReader(big))
	require.NoError(t, err)
	req.Header.Set("Authorization", "Bearer "+alice.secret)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	assert.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
}

func bytesReader(b []byte) *bytes.Reader { return bytes.NewReader(b) }

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// While Dagu admits no run, a new message is refused with the reason, as a
// busy agent is, and queues nothing; a replay still answers with its task.
func TestA2AClosedAdmissionRefusesNewMessages(t *testing.T) {
	env := newA2AEnv(t, true)
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	task := taskFrom(t, env.rpc(t, "hello", alice.secret, "SendMessage", a2aMessage("c1", map[string]any{"PROMPT": "x"}, nil)))

	const reason = "Dagu is stopping and admits no new runs"
	env.admission.Close(reason)
	refused := env.rpc(t, "hello", alice.secret, "SendMessage", a2aMessage("c2", map[string]any{"PROMPT": "x"}, nil))
	requireRPCError(t, refused, codeUnsupportedOps)
	assert.Contains(t, refused.Error.Message, reason)

	replay := taskFrom(t, env.rpc(t, "hello", alice.secret, "SendMessage", a2aMessage("c1", map[string]any{"PROMPT": "x"}, nil)))
	assert.Equal(t, task.ID, replay.ID)
	items, err := env.server.QueueStore.List(env.server.Context, "hello")
	require.NoError(t, err)
	assert.Len(t, items, 1, "the refused message queued no run")
}

// An agent whose DAG sets disabled: true refuses a new message with the
// reason and queues nothing.
func TestA2ADisabledDAGRefusesNewMessages(t *testing.T) {
	env := newA2AEnv(t, true)
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	env.writeDAG(t, "off", "disabled: true\n"+a2aDAGSpec)
	env.publish(t, "off", "dag: off\ntext_param: PROMPT\n")

	refused := env.rpc(t, "off", alice.secret, "SendMessage", a2aMessage("d1", map[string]any{"PROMPT": "x"}, nil))
	requireRPCError(t, refused, codeUnsupportedOps)
	assert.Contains(t, refused.Error.Message, "disabled")
	items, err := env.server.QueueStore.List(env.server.Context, "off")
	require.NoError(t, err)
	assert.Empty(t, items)
}

func TestA2AConcurrentDuplicatesStartOneRun(t *testing.T) {
	env := newA2AEnv(t, true)
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)

	const n = 8
	bodies := make([][]byte, n)
	errs := make([]error, n)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range bodies {
		wg.Go(func() {
			<-start
			bodies[i], errs[i] = env.rpcRaw(alice.secret, "hello", "SendMessage", a2aMessage("same", map[string]any{"PROMPT": "x"}, nil))
		})
	}
	close(start)
	wg.Wait()

	ids := make([]string, n)
	for i := range bodies {
		require.NoError(t, errs[i])
		var out a2aReply
		require.NoError(t, json.Unmarshal(bodies[i], &out))
		ids[i] = taskFrom(t, out).ID
		assert.Equal(t, ids[0], ids[i])
	}
	assert.NotEmpty(t, ids[0])
	items, err := env.server.QueueStore.List(env.server.Context, "hello")
	require.NoError(t, err)
	assert.Len(t, items, 1)
}

func TestA2ACancelActiveRun(t *testing.T) {
	env := newA2AEnv(t, true)
	env.writeDAG(t, "hold", "params:\n  - name: PROMPT\n    type: string\nsteps:\n  - name: hold\n    run: sleep 60\n")
	env.publish(t, "hold", "dag: hold\n")
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	task := taskFrom(t, env.rpc(t, "hold", alice.secret, "SendMessage", a2aMessage("h1", map[string]any{"PROMPT": "x"}, nil)))
	test.ProcessQueuedInlineRun(t, env.server, "hold")

	env.waitState(t, "hold", alice, task.ID, "TASK_STATE_WORKING")
	taskFrom(t, env.rpc(t, "hold", alice.secret, "CancelTask", map[string]any{"id": task.ID}))
	env.waitState(t, "hold", alice, task.ID, "TASK_STATE_CANCELED")
}

func TestA2ABlockingWaitReturnsCurrentTaskAtLimit(t *testing.T) {
	env := newA2AEnv(t, true)
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	msg := a2aMessage("w1", map[string]any{"PROMPT": "x"}, nil)
	delete(msg, "configuration")
	started := time.Now()
	task := taskFrom(t, env.rpc(t, "hello", alice.secret, "SendMessage", msg))
	elapsed := time.Since(started)
	assert.Equal(t, "TASK_STATE_SUBMITTED", task.Status.State, "the queued run has not started")
	assert.GreaterOrEqual(t, elapsed, 2*time.Second, "waits up to a2a.max_wait")
	assert.Less(t, elapsed, 10*time.Second)
}

// A run whose attempt exists but whose status never appeared is never admitted
// again: the replay answers InternalError and leaks nothing.
func TestA2AHalfAdmittedRunIsNotEnqueuedAgain(t *testing.T) {
	env := newA2AEnv(t, true)
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	dag, err := env.server.DAGRepository.GetDetails(env.server.Context, "hello", persis.DAGLoadOptions{})
	require.NoError(t, err)
	runID := a2ainbound.RunID(a2ainbound.Subject{Type: "service_account", ID: alice.account}, "stuck", time.Now())
	_, err = env.server.DAGRunRepository.CreateAttempt(env.server.Context, dag, time.Now(), runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)

	var out struct {
		Error *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	env.server.Client().Post("/a2a/agents/hello", map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "SendMessage",
		"params": a2aMessage("stuck", map[string]any{"PROMPT": "x"}, nil),
	}).WithBearerToken(alice.secret).ExpectStatus(http.StatusOK).Send(t).Unmarshal(t, &out)
	require.NotNil(t, out.Error)
	assert.Equal(t, -32603, out.Error.Code)
	assert.Equal(t, "internal error", out.Error.Message)
	assert.NotContains(t, out.Error.Message, "status")

	items, err := env.server.QueueStore.List(env.server.Context, "hello")
	require.NoError(t, err)
	assert.Empty(t, items, "no run is queued for the half-admitted message")
}

// A copy of a message that arrives the day after the first one gets the task
// of the first one and queues no run.
func TestA2ACopyFromTheDayBeforeIsReplayed(t *testing.T) {
	env := newA2AEnv(t, true)
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	ctx := env.server.Context
	dag, err := env.server.DAGRepository.GetDetails(ctx, "hello", persis.DAGLoadOptions{})
	require.NoError(t, err)
	subject := a2ainbound.Subject{Type: "service_account", ID: alice.account}
	yesterday := time.Now().UTC().AddDate(0, 0, -1)
	runID := a2ainbound.RunID(subject, "m1", yesterday)
	attempt, err := env.server.DAGRunRepository.CreateAttempt(ctx, dag, yesterday, runID, persis.DAGRunCreateAttemptOptions{})
	require.NoError(t, err)
	require.NoError(t, attempt.Open(ctx))
	require.NoError(t, attempt.Write(ctx, ir.NewStatusBuilder(dag).Create(runID, ir.Queued, 0, yesterday,
		ir.WithAttemptID(attempt.ID()), ir.WithTriggerSubject(&ir.TriggerSubject{Type: subject.Type, ID: subject.ID}),
		func(status *ir.DAGRunStatus) { status.ParamsList = []string{"PROMPT=x"} })))
	require.NoError(t, attempt.Close(ctx))

	task := taskFrom(t, env.rpc(t, "hello", alice.secret, "SendMessage", a2aMessage("m1", map[string]any{"PROMPT": "x"}, nil)))
	assert.Equal(t, runID, task.ID)
	items, err := env.server.QueueStore.List(ctx, "hello")
	require.NoError(t, err)
	assert.Empty(t, items, "no run is queued for the copy")
}

const catalogPath = "/.well-known/ai-catalog.json"

func catalogURLs(t *testing.T, env *a2aEnv, token string) []string {
	t.Helper()
	var doc struct {
		SpecVersion string `json:"specVersion"`
		Entries     []struct {
			Identifier string   `json:"identifier"`
			URL        string   `json:"url"`
			Tags       []string `json:"tags"`
		} `json:"entries"`
	}
	resp := env.get(t, catalogPath, token, http.StatusOK)
	assert.Contains(t, resp.Body, `"entries":[`)
	resp.Unmarshal(t, &doc)
	assert.Equal(t, "0.9", doc.SpecVersion)
	urls := []string{}
	for _, e := range doc.Entries {
		assert.Equal(t, e.Identifier, e.URL)
		assert.NotNil(t, e.Tags)
		urls = append(urls, e.URL)
	}
	return urls
}

func TestA2ACatalogDisabledAnd401(t *testing.T) {
	off := newA2AEnv(t, false)
	resp := off.get(t, catalogPath, "", http.StatusNotFound)
	assert.NotContains(t, resp.Body, "<html")

	env := newA2AEnv(t, true)
	legacy := env.key(t, "legacy", api.UserRoleAdmin, "", api.CreateAPIKeyRequestAllowedSurfacesRestApi)
	env.get(t, catalogPath, "", http.StatusUnauthorized)
	env.get(t, catalogPath, "dagu_invalid", http.StatusUnauthorized)
	env.get(t, catalogPath, legacy.secret, http.StatusUnauthorized)
	env.get(t, catalogPath, env.admin, http.StatusUnauthorized)
}

func TestA2ACatalogReflectsAccessAndChanges(t *testing.T) {
	env := newA2AEnv(t, true)
	card := "http://dagu.example.test/a2a/agents/default/hello/.well-known/agent-card.json"
	operator := env.key(t, "op", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	viewer := env.key(t, "viewer", api.UserRoleViewer, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	env.publish(t, "bad", "dag: hello\nunknown: 1\n")

	assert.Equal(t, []string{card}, catalogURLs(t, env, operator.secret))
	assert.Empty(t, catalogURLs(t, env, viewer.secret), "a caller who may not run the DAG sees nothing")

	env.publish(t, "hello", "dag: hello\nretired: true\n")
	assert.Empty(t, catalogURLs(t, env, operator.secret))
	env.publish(t, "hello", "dag: hello\n")
	assert.Equal(t, []string{card}, catalogURLs(t, env, operator.secret))
	require.NoError(t, os.Remove(filepath.Join(env.dir, "hello.yaml")))
	assert.Empty(t, catalogURLs(t, env, operator.secret))
}

// A streaming message runs the DAG and the stream ends with the outputs
// artifact and the completed status, with or without stream_progress. The DAG
// has no ACP step, so no tool progress appears.
func TestA2AStreamingMessageEndsWithOutputsAndCompletion(t *testing.T) {
	for _, extra := range []string{"", "stream_progress: true\n"} {
		// The stream is bounded by max_wait, which starts before the run does.
		env := newA2AEnv(t, true, test.WithConfigMutator(func(cfg *config.Config) {
			cfg.Server.A2A.MaxWait = 30 * time.Second
		}))
		env.publish(t, "hello", "dag: hello\ntext_param: PROMPT\n"+extra)
		alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
		type reply struct {
			body []byte
			err  error
		}
		got := make(chan reply, 1)
		go func() {
			body, err := env.rpcRaw(alice.secret, "hello", "SendStreamingMessage", a2aMessage("s1", map[string]any{"PROMPT": "hi"}, nil))
			got <- reply{body, err}
		}()
		require.Eventually(t, func() bool {
			items, err := env.server.QueueStore.List(env.server.Context, "hello")
			return err == nil && len(items) == 1
		}, 10*time.Second, 20*time.Millisecond)

		test.ProcessQueuedInlineRun(t, env.server, "hello")

		select {
		case r := <-got:
			require.NoError(t, r.err)
			stream := string(r.body)
			assert.Contains(t, stream, `"outputs"`)
			assert.Contains(t, stream, "TASK_STATE_COMPLETED")
			assert.NotContains(t, stream, "toolCall")
		case <-time.After(60 * time.Second):
			t.Fatal("the stream did not end with the run")
		}
	}
}

const a2aTextSpec = `params:
  - name: PROMPT
    type: string
outputs:
  answer: ${say.outputs.answer}
steps:
  - id: say
    run: printf 'answer=**Done** %s\n' "$PROMPT" >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: answer
`

// stream starts a streaming call and returns its events once the first one,
// the task as it stands, has arrived, so a run processed after that cannot
// end before the stream follows it. The stream ends with the task.
func (e *a2aEnv) stream(t *testing.T, token, agent, method string, params any) io.Reader {
	t.Helper()
	resp, err := e.postRPC(token, agent, method, params)
	require.NoError(t, err)
	t.Cleanup(func() { _ = resp.Body.Close() })
	require.Equal(t, http.StatusOK, resp.StatusCode)
	events := bufio.NewReader(resp.Body)
	for {
		line, err := events.ReadString('\n')
		require.NoError(t, err, "the stream ended before its first event: %s", line)
		if strings.HasPrefix(line, "data:") {
			return events
		}
	}
}

// With text_output, SendMessage, SendStreamingMessage, GetTask and
// SubscribeToTask all return the single text part; without it the artifact
// stays a JSON data part.
func TestA2ATextOutputIsSameOnEveryPath(t *testing.T) {
	env := newA2AEnv(t, true, test.WithConfigMutator(func(cfg *config.Config) {
		cfg.Server.A2A.MaxWait = 30 * time.Second
	}))
	env.writeDAG(t, "texty", a2aTextSpec)
	env.publish(t, "texty", "dag: texty\ntext_param: PROMPT\ntext_output: answer\n")
	env.writeDAG(t, "plaindag", a2aTextSpec)
	env.publish(t, "plain", "dag: plaindag\n")
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)
	const want = `"parts":[{"text":"**Done** hi","mediaType":"text/plain"}]`
	blocking := func(id string) map[string]any {
		msg := a2aMessage(id, map[string]any{"PROMPT": "hi"}, nil)
		delete(msg, "configuration")
		return msg
	}
	rest := func(events io.Reader) string {
		body, err := io.ReadAll(events)
		require.NoError(t, err)
		return string(body)
	}

	// given a blocking SendMessage, when its run ends, then it answers the text part
	send := make(chan string, 1)
	go func() {
		body, err := env.rpcRaw(alice.secret, "texty", "SendMessage", blocking("t1"))
		if err != nil {
			send <- "error: " + err.Error()
			return
		}
		send <- string(body)
	}()
	require.Eventually(t, func() bool {
		items, err := env.server.QueueStore.List(env.server.Context, "texty")
		return err == nil && len(items) == 1
	}, 10*time.Second, 20*time.Millisecond)
	test.ProcessQueuedInlineRun(t, env.server, "texty")
	select {
	case body := <-send:
		assert.Contains(t, body, want)
	case <-time.After(60 * time.Second):
		t.Fatal("SendMessage did not answer")
	}

	// and a streaming message ends with it
	events := env.stream(t, alice.secret, "texty", "SendStreamingMessage", blocking("t2"))
	test.ProcessQueuedInlineRun(t, env.server, "texty")
	assert.Contains(t, rest(events), want)

	// and so does SubscribeToTask on a run that is still queued
	queued := taskFrom(t, env.rpc(t, "texty", alice.secret, "SendMessage", a2aMessage("t3", map[string]any{"PROMPT": "hi"}, nil)))
	events = env.stream(t, alice.secret, "texty", "SubscribeToTask", map[string]any{"id": queued.ID})
	test.ProcessQueuedInlineRun(t, env.server, "texty")
	assert.Contains(t, rest(events), want)

	// and GetTask answers the same part
	raw, err := env.rpcRaw(alice.secret, "texty", "GetTask", map[string]any{"id": queued.ID})
	require.NoError(t, err)
	assert.Contains(t, string(raw), want)

	// without text_output the same DAG keeps the JSON artifact
	plain := taskFrom(t, env.rpc(t, "plain", alice.secret, "SendMessage", a2aMessage("t4", map[string]any{"PROMPT": "hi"}, nil)))
	test.ProcessQueuedInlineRun(t, env.server, "plaindag")
	done := env.waitState(t, "plain", alice, plain.ID, "TASK_STATE_COMPLETED")
	assert.JSONEq(t, `{"answer":"**Done** hi"}`, string(done.Artifacts[0].Parts[0].Data))
}

const a2aChatSpec = `params:
  - name: PROMPT
    type: string
outputs:
  answer: ${reply.outputs.answer}
steps:
  - id: reply
    action: chat.completion
    with:
      provider: local
      model: test-model
      base_url: %s
      prompt: ${PROMPT}
    output_schema:
      type: object
      properties:
        answer:
          type: string
      required: [answer]
`

// A chat step's reply, a string property of its output_schema, can be the
// text_output: the agent answers with the reply as text.
func TestA2ATextOutputFromChatStep(t *testing.T) {
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"choices":[{"index":0,"finish_reason":"stop",`+
			`"message":{"role":"assistant","content":"{\"answer\":\"**Done**\"}"}}]}`)
	}))
	t.Cleanup(model.Close)
	env := newA2AEnv(t, true)
	env.writeDAG(t, "replier", fmt.Sprintf(a2aChatSpec, model.URL))
	env.publish(t, "replier", "dag: replier\ntext_param: PROMPT\ntext_output: answer\n")
	alice := env.key(t, "alice", api.UserRoleOperator, "", api.CreateAPIKeyRequestAllowedSurfacesA2a)

	task := taskFrom(t, env.rpc(t, "replier", alice.secret, "SendMessage", a2aMessage("c1", map[string]any{"PROMPT": "hi"}, nil)))
	test.ProcessQueuedInlineRun(t, env.server, "replier")

	done := env.waitState(t, "replier", alice, task.ID, "TASK_STATE_COMPLETED")
	require.Len(t, done.Artifacts, 1)
	require.Len(t, done.Artifacts[0].Parts, 1)
	assert.Equal(t, "**Done**", done.Artifacts[0].Parts[0].Text)
	assert.Equal(t, "text/plain", done.Artifacts[0].Parts[0].MediaType)
}
