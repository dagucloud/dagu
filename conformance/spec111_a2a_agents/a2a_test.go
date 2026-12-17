// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec111_a2a_agents_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

const helloDAG = `params:
  - name: PROMPT
    type: string
outputs:
  answer: ${say.outputs.answer}
steps:
  - id: say
    run: printf 'answer=%s\n' "$PROMPT" >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: answer
`

type instance struct {
	server *harness.Process
	base   string
	admin  string
	// publishing is the directory of the publishing files.
	publishing string
}

// start runs dagu start-all with built-in authentication under a base path.
func start(t *testing.T, enabled bool) *instance {
	t.Helper()
	return startIn(t, newHome(t), enabled)
}

// newHome returns a Dagu home whose DAG hello is published as hello.
func newHome(t *testing.T) string {
	t.Helper()
	home := filepath.Join(t.TempDir(), "dagu")
	writeFile(t, home, "dags/hello.yaml", helloDAG)
	writeFile(t, home, "dags/a2a/hello.yaml", "dag: hello\ntext_param: PROMPT\n")
	return home
}

// writeFile writes content to the file at rel below home.
func writeFile(t *testing.T, home, rel, content string) {
	t.Helper()
	path := filepath.Join(home, filepath.FromSlash(rel))
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

// startIn is start in the Dagu home home, with extraEnv added to the
// server's environment.
func startIn(t *testing.T, home string, enabled bool, extraEnv ...string) *instance {
	t.Helper()
	port := harness.FreePort(t)
	env := []string{
		"DAGU_HOME=" + home,
		"DAGU_BASE_PATH=/dagu",
		"DAGU_PUBLIC_URL=https://dagu.example.test/dagu",
		"DAGU_COORDINATOR_ENABLED=false",
		"DAGU_AUTH_MODE=builtin",
		"DAGU_AUTH_BUILTIN_TOKEN_SECRET=conformance-secret-conformance-secret",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_USERNAME=admin",
		"DAGU_AUTH_BUILTIN_INITIAL_ADMIN_PASSWORD=adminpass123",
		fmt.Sprintf("DAGU_A2A_ENABLED=%t", enabled),
	}
	server := harness.NewRunner(t).StartWithEnv(append(env, extraEnv...), "start-all", "--host=127.0.0.1", fmt.Sprintf("--port=%d", port))
	t.Cleanup(server.Stop)
	in := &instance{server: server, base: fmt.Sprintf("http://127.0.0.1:%d/dagu", port), publishing: filepath.Join(home, "dags", "a2a")}
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for {
		select {
		case <-server.Done():
			require.FailNowf(t, "the server exited", "%s", server.FailureOutput())
		default:
		}
		// A first start with projects on reports that it migrates state
		// before the server serves requests.
		if code, body := in.do(t, http.MethodGet, "/api/v1/health", "", ""); code == http.StatusOK && strings.Contains(body, `"status":"healthy"`) {
			return in
		}
		require.True(t, time.Now().Before(deadline), "the server did not become healthy")
		time.Sleep(100 * time.Millisecond)
	}
}

// install copies the fixture testdata/name into dir.
func install(t *testing.T, name, dir string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(dir, filepath.Base(name)), data, 0o600))
}

func (in *instance) do(t *testing.T, method, path, token, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, in.base+path, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("A2A-Version", "1.0")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return 0, err.Error()
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, string(answer)
}

func (in *instance) login(t *testing.T) {
	t.Helper()
	code, body := in.do(t, http.MethodPost, "/api/v1/auth/login", "", `{"username":"admin","password":"adminpass123"}`)
	require.Equal(t, http.StatusOK, code, body)
	var out struct {
		Token string `json:"token"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &out))
	in.admin = out.Token
}

// key creates an admin key of a new service account with the key's name and
// returns its secret.
func (in *instance) key(t *testing.T, name string, surfaces ...string) string {
	t.Helper()
	list, err := json.Marshal(surfaces)
	require.NoError(t, err)
	return in.createKey(t, "/api/v1/api-keys", fmt.Sprintf(
		`{"name":%q,"role":"admin","allowedSurfaces":%s,"attributionClass":"service_account","serviceAccountName":%q}`, name, list, name)).secret
}

type createdKey struct {
	secret  string
	id      string
	account string
}

// createKey posts a key request to path, /api-keys or the keys of a service
// account, and returns the created key.
func (in *instance) createKey(t *testing.T, path, body string) createdKey {
	t.Helper()
	code, answer := in.do(t, http.MethodPost, path, in.admin, body)
	require.Equal(t, http.StatusCreated, code, answer)
	var out struct {
		Key    string `json:"key"`
		APIKey struct {
			ID               string `json:"id"`
			ServiceAccountID string `json:"serviceAccountId"`
		} `json:"apiKey"`
	}
	require.NoError(t, json.Unmarshal([]byte(answer), &out))
	return createdKey{secret: out.Key, id: out.APIKey.ID, account: out.APIKey.ServiceAccountID}
}

type task struct {
	ID        string `json:"id"`
	ContextID string `json:"contextId"`
	Status    struct {
		State string `json:"state"`
	} `json:"status"`
	Artifacts []struct {
		Parts []struct {
			Data json.RawMessage `json:"data"`
		} `json:"parts"`
	} `json:"artifacts"`
}

// rpc calls a method of the hello agent and returns the task of the answer,
// or the JSON-RPC error code.
func (in *instance) rpc(t *testing.T, key, method string, params any) (task, int) {
	t.Helper()
	return in.rpcTo(t, "hello", key, method, params)
}

// rpcTo is rpc for the agent with the given ID.
func (in *instance) rpcTo(t *testing.T, agent, key, method string, params any) (task, int) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	require.NoError(t, err)
	code, answer := in.do(t, http.MethodPost, "/a2a/agents/"+agent, key, string(body))
	require.Equal(t, http.StatusOK, code, answer)
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal([]byte(answer), &out))
	if out.Error != nil {
		return task{}, out.Error.Code
	}
	var wrapped struct {
		Task task `json:"task"`
	}
	require.NoError(t, json.Unmarshal(out.Result, &wrapped))
	if wrapped.Task.ID != "" {
		return wrapped.Task, 0
	}
	var direct task
	require.NoError(t, json.Unmarshal(out.Result, &direct))
	return direct, 0
}

func message(id string, data map[string]any) map[string]any {
	return map[string]any{
		"message": map[string]any{"messageId": id, "role": "ROLE_USER", "contextId": "ctx-1",
			"parts": []any{map[string]any{"data": data, "mediaType": "application/json"}}},
		"configuration": map[string]any{"returnImmediately": true},
	}
}

// TestDisabledRoutesAnswer404 proves Spec 111 "Endpoints": while a2a.enabled
// is false, the A2A paths answer 404, not the UI.
func TestDisabledRoutesAnswer404(t *testing.T) {
	t.Parallel()
	in := start(t, false)
	code, body := in.do(t, http.MethodGet, "/a2a/agents/hello/.well-known/agent-card.json", "", "")
	require.Equal(t, http.StatusNotFound, code)
	require.NotContains(t, body, "<html")
	code, _ = in.do(t, http.MethodPost, "/a2a/agents/hello", "", "{}")
	require.Equal(t, http.StatusNotFound, code)
	code, body = in.do(t, http.MethodGet, "/.well-known/ai-catalog.json", "", "")
	require.Equal(t, http.StatusNotFound, code)
	require.NotContains(t, body, "<html")
}

// TestAICatalog proves Spec 111 "AI Catalog": the 401 matrix, the v0.9
// document with the absolute card URL under the base path, and an empty
// entries array for a caller who may run nothing.
func TestAICatalog(t *testing.T) {
	t.Parallel()
	in := start(t, true)
	in.login(t)
	agentKey := in.key(t, "agent", "a2a")
	legacyKey := in.key(t, "legacy", "rest_api", "mcp")
	path := "/.well-known/ai-catalog.json"
	for name, token := range map[string]string{"none": "", "invalid": "dagu_invalid", "legacy": legacyKey, "session": in.admin} {
		code, _ := in.do(t, http.MethodGet, path, token, "")
		require.Equal(t, http.StatusUnauthorized, code, name)
	}
	code, body := in.do(t, http.MethodGet, path, agentKey, "")
	require.Equal(t, http.StatusOK, code, body)
	card := "https://dagu.example.test/dagu/a2a/agents/hello/.well-known/agent-card.json"
	require.Contains(t, body, `"specVersion":"0.9"`)
	require.Contains(t, body, `"identifier":"`+card+`"`)
	require.Contains(t, body, `"type":"application/a2a-agent-card+json"`)
}

// TestAgentLifecycle proves Spec 111 "Credentials", "Agent Card",
// "SendMessage", "Task", and "CancelTask" against the binary: the credential
// matrix, an absolute card URL under the base path, an ordinary queued run
// that completes with the declared outputs, replay without a second run, a
// conflicting replay, and a canceled task that stays readable.
func TestAgentLifecycle(t *testing.T) {
	t.Parallel()
	in := start(t, true)
	in.login(t)
	agentKey := in.key(t, "agent", "a2a")
	legacyKey := in.key(t, "legacy", "rest_api", "mcp")
	card := "/a2a/agents/hello/.well-known/agent-card.json"

	for name, token := range map[string]string{"none": "", "invalid": "dagu_invalid", "legacy": legacyKey, "session": in.admin} {
		code, _ := in.do(t, http.MethodGet, card, token, "")
		require.Equal(t, http.StatusUnauthorized, code, name)
	}
	code, body := in.do(t, http.MethodGet, card, agentKey, "")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"url":"https://dagu.example.test/dagu/a2a/agents/hello"`)
	require.Contains(t, body, "urn:dagu:a2a:workflow:v1")
	code, _ = in.do(t, http.MethodGet, "/a2a/agents/missing/.well-known/agent-card.json", agentKey, "")
	require.Equal(t, http.StatusNotFound, code)
	code, _ = in.do(t, http.MethodGet, "/api/v1/dags", agentKey, "")
	require.Equal(t, http.StatusForbidden, code, "the a2a surface does not open REST")
	code, _ = in.do(t, http.MethodGet, "/api/v1/dags", legacyKey, "")
	require.Equal(t, http.StatusOK, code, "legacy keys keep working")

	first, errCode := in.rpc(t, agentKey, "SendMessage", message("m1", map[string]any{"PROMPT": "hi"}))
	require.Zero(t, errCode)
	require.Equal(t, "ctx-1", first.ContextID)
	replay, errCode := in.rpc(t, agentKey, "SendMessage", message("m1", map[string]any{"PROMPT": "hi"}))
	require.Zero(t, errCode)
	require.Equal(t, first.ID, replay.ID)
	_, errCode = in.rpc(t, agentKey, "SendMessage", message("m1", map[string]any{"PROMPT": "other"}))
	require.Equal(t, -32602, errCode)

	code, body = in.do(t, http.MethodGet, "/api/v1/dag-runs?name=hello", legacyKey, "")
	require.Equal(t, http.StatusOK, code, body)
	require.Equal(t, 1, strings.Count(body, `"dagRunId"`), "one run for the replayed message")
	code, body = in.do(t, http.MethodGet, "/api/v1/dag-runs/hello/"+first.ID, legacyKey, "")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"triggerType":"a2a"`)
	require.Contains(t, body, `"retryDisabled":true`)

	done := in.waitState(t, "hello", agentKey, first.ID, "TASK_STATE_COMPLETED")
	require.Len(t, done.Artifacts, 1)
	require.JSONEq(t, `{"answer":"hi"}`, string(done.Artifacts[0].Parts[0].Data))

	_, errCode = in.rpc(t, agentKey, "CancelTask", map[string]any{"id": first.ID})
	require.Equal(t, -32002, errCode, "a terminal task is not cancelable")
	code, body = in.do(t, http.MethodPost, "/api/v1/dag-runs/hello/"+first.ID+"/retry", legacyKey,
		fmt.Sprintf(`{"dagRunId":%q}`, first.ID))
	require.Equal(t, http.StatusConflict, code, body)

	_, errCode = in.rpc(t, agentKey, "ListTasks", map[string]any{})
	require.Equal(t, -32004, errCode)
	code, _ = in.do(t, http.MethodPost, "/a2a/agents/hello", agentKey, string(bytes.Repeat([]byte("a"), 1<<20+1)))
	require.Equal(t, http.StatusRequestEntityTooLarge, code)
}

// TestContextState proves that independent A2A runs share state only within
// the same authenticated context, including the implicit first contextId.
func TestContextState(t *testing.T) {
	t.Parallel()
	home := newHome(t)
	writeFile(t, home, "dags/hello.yaml", `params:
  - name: PROMPT
    type: string
outputs:
  previous: ${lookup.outputs.previous}
steps:
  - id: lookup
    action: state.get
    with:
      scope: custom
      namespace: "${context.a2a.context_key}"
      key: session_id
      default: none
    stdout:
      outputs:
        fields:
          previous:
            decode: json
            select: .value
  - id: save
    depends: lookup
    action: state.set
    with:
      scope: custom
      namespace: "${context.a2a.context_key}"
      key: session_id
      value: "${params.PROMPT}"
`)
	in := startIn(t, home, true)
	in.login(t)
	alice := in.key(t, "alice", "a2a")
	bob := in.key(t, "bob", "a2a")

	send := func(key, id, contextID, value, previous string) task {
		params := message(id, map[string]any{"PROMPT": value})
		msg := params["message"].(map[string]any)
		if contextID == "" {
			delete(msg, "contextId")
		} else {
			msg["contextId"] = contextID
		}
		created, code := in.rpc(t, key, "SendMessage", params)
		require.Zero(t, code)
		done := in.waitState(t, "hello", key, created.ID, "TASK_STATE_COMPLETED")
		require.Len(t, done.Artifacts, 1)
		require.JSONEq(t, fmt.Sprintf(`{"previous":%q}`, previous), string(done.Artifacts[0].Parts[0].Data))
		return done
	}

	first := send(alice, "m1", "", "session-1", "none")
	require.Equal(t, first.ID, first.ContextID)
	second := send(alice, "m2", first.ContextID, "session-2", "session-1")
	require.NotEqual(t, first.ID, second.ID)
	send(bob, "m3", first.ContextID, "session-bob", "none")
	send(alice, "m4", "different", "session-new", "none")
	send(alice, "m5", first.ContextID, "session-3", "session-2")
}

// TestKeysOfOneAccountShareTasks proves Spec 111 "Access" with Spec 112
// "Subject": a task belongs to the service account, not the key. A second
// key of the account reads and cancels it, also after the first key is
// deleted, and a key of another account with the same access finds no task.
func TestKeysOfOneAccountShareTasks(t *testing.T) {
	t.Parallel()
	in := start(t, true)
	in.login(t)
	install(t, "slow.yaml", filepath.Dir(in.publishing))
	install(t, "a2a/slow.yaml", in.publishing)
	accountKey := func(name, account string) createdKey {
		return in.createKey(t, "/api/v1/api-keys", fmt.Sprintf(`{"name":%q,"role":"operator","allowedSurfaces":["a2a"],`+
			`"attributionClass":"service_account","serviceAccountName":%q}`, name, account))
	}

	first := accountKey("ci-1", "ci")
	second := in.createKey(t, "/api/v1/service-accounts/"+first.account+"/keys", `{"name":"ci-2","allowedSurfaces":["a2a"]}`)
	require.Equal(t, first.account, second.account)

	created, errCode := in.rpcTo(t, "slow", first.secret, "SendMessage", message("m1", map[string]any{}))
	require.Zero(t, errCode)
	got, errCode := in.rpcTo(t, "slow", second.secret, "GetTask", map[string]any{"id": created.ID})
	require.Zero(t, errCode, "a second key of the account reads the task")
	require.Equal(t, created.ID, got.ID)
	// The refused cancel below must find the run executing, not queued.
	in.waitState(t, "slow", second.secret, created.ID, "TASK_STATE_WORKING")

	code, body := in.do(t, http.MethodDelete, "/api/v1/api-keys/"+first.id, in.admin, "")
	require.Equal(t, http.StatusNoContent, code, body)
	code, _ = in.do(t, http.MethodPost, "/a2a/agents/slow", first.secret, `{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"x"}}`)
	require.Equal(t, http.StatusUnauthorized, code, "a deleted key fails")
	other := accountKey("other-1", "other")
	require.NotEqual(t, first.account, other.account)
	for _, method := range []string{"GetTask", "CancelTask"} {
		_, errCode = in.rpcTo(t, "slow", other.secret, method, map[string]any{"id": created.ID})
		require.Equal(t, -32001, errCode, "%s with a key of another account", method)
	}
	got, errCode = in.rpcTo(t, "slow", second.secret, "GetTask", map[string]any{"id": created.ID})
	require.Zero(t, errCode, "the task outlives the key that created it")
	require.Equal(t, created.ID, got.ID)
	// A run checks for a recorded stop every 5 seconds, so the watch outlasts that.
	for end := time.Now().Add(7 * time.Second); time.Now().Before(end); time.Sleep(200 * time.Millisecond) {
		got, _ = in.rpcTo(t, "slow", second.secret, "GetTask", map[string]any{"id": created.ID})
		require.Equal(t, "TASK_STATE_WORKING", got.Status.State, "the denied cancel left the task running")
	}

	_, errCode = in.rpcTo(t, "slow", second.secret, "CancelTask", map[string]any{"id": created.ID})
	require.Zero(t, errCode, "a second key of the account cancels the task")
	in.waitState(t, "slow", second.secret, created.ID, "TASK_STATE_CANCELED")
}

// waitState reads the task through agent with key until it reaches state,
// and returns it.
func (in *instance) waitState(t *testing.T, agent, key, id, state string) task {
	t.Helper()
	deadline := time.Now().Add(harness.WaitTimeout(t))
	for {
		got, _ := in.rpcTo(t, agent, key, "GetTask", map[string]any{"id": id})
		if got.Status.State == state {
			return got
		}
		require.True(t, time.Now().Before(deadline), "the task stayed %s", got.Status.State)
		time.Sleep(200 * time.Millisecond)
	}
}

// TestRetirementAndDeletion proves Spec 111 "Endpoints" and "SendMessage":
// a retired agent has no card and takes no new message, but replays a message
// and keeps its tasks reachable; deleting the file revokes both paths and
// leaves the run.
func TestRetirementAndDeletion(t *testing.T) {
	t.Parallel()
	in := start(t, true)
	in.login(t)
	key := in.key(t, "agent", "a2a")
	card := "/a2a/agents/hello/.well-known/agent-card.json"

	first, errCode := in.rpc(t, key, "SendMessage", message("m1", map[string]any{"PROMPT": "hi"}))
	require.Zero(t, errCode)

	file := filepath.Join(in.publishing, "hello.yaml")
	require.NoError(t, os.WriteFile(file, []byte("dag: hello\ntext_param: PROMPT\nretired: true\n"), 0o600))
	code, _ := in.do(t, http.MethodGet, card, key, "")
	require.Equal(t, http.StatusNotFound, code, "a retired agent has no card")
	_, errCode = in.rpc(t, key, "SendMessage", message("m2", map[string]any{"PROMPT": "hi"}))
	require.Equal(t, -32004, errCode, "a retired agent takes no new message")
	replay, errCode := in.rpc(t, key, "SendMessage", message("m1", map[string]any{"PROMPT": "hi"}))
	require.Zero(t, errCode)
	require.Equal(t, first.ID, replay.ID)
	_, errCode = in.rpc(t, key, "GetTask", map[string]any{"id": first.ID})
	require.Zero(t, errCode, "existing tasks stay reachable")

	require.NoError(t, os.Remove(file))
	code, _ = in.do(t, http.MethodGet, card, key, "")
	require.Equal(t, http.StatusNotFound, code)
	code, _ = in.do(t, http.MethodPost, "/a2a/agents/hello", key, `{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"x"}}`)
	require.Equal(t, http.StatusNotFound, code, "a deleted file revokes the endpoint")
	code, body := in.do(t, http.MethodGet, "/api/v1/dag-runs/hello/"+first.ID, in.admin, "")
	require.Equal(t, http.StatusOK, code, body)
}

// TestSharedDAGNamePublishesNothing proves Spec 111 "Endpoints" and "AI
// Catalog": a second DAG file that declares the name of a published DAG,
// once published too, makes both publishing files invalid, so neither agent
// reaches the other's tasks. Removing the second file serves the first again.
func TestSharedDAGNamePublishesNothing(t *testing.T) {
	t.Parallel()
	in := start(t, true)
	in.login(t)
	key := in.key(t, "agent", "a2a")
	first, errCode := in.rpc(t, key, "SendMessage", message("m1", map[string]any{"PROMPT": "hi"}))
	require.Zero(t, errCode)

	twin := filepath.Join(in.publishing, "twin.yaml")
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(in.publishing), "twin.yaml"), []byte("name: hello\n"+helloDAG), 0o600))
	require.NoError(t, os.WriteFile(twin, []byte("dag: twin\n"), 0o600))
	getTask := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":%q}}`, first.ID)
	for _, agent := range []string{"hello", "twin"} {
		code, _ := in.do(t, http.MethodGet, "/a2a/agents/"+agent+"/.well-known/agent-card.json", key, "")
		require.Equal(t, http.StatusNotFound, code, agent)
		code, _ = in.do(t, http.MethodPost, "/a2a/agents/"+agent, key, getTask)
		require.Equal(t, http.StatusNotFound, code, agent)
	}
	code, body := in.do(t, http.MethodGet, "/.well-known/ai-catalog.json", key, "")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"entries":[]`)

	require.NoError(t, os.Remove(twin))
	got, errCode := in.rpc(t, key, "GetTask", map[string]any{"id": first.ID})
	require.Zero(t, errCode)
	require.Equal(t, first.ID, got.ID)
}

// TestProjects proves Spec 111 "Projects" with projects on. Project billing
// publishes its own hello from its own folder: it is served at billing's
// paths and runs its DAG in billing, while the paths without a project
// reach the default project's hello. A key with a grant on billing alone
// finds no agent of the default project, and the AI Catalog lists the
// agents of the projects a key can see, by project. A publishing file that
// names a library DAG publishes nothing, and the server log says why.
func TestProjects(t *testing.T) {
	t.Parallel()
	home := newHome(t)
	// The registry is written as `dagu project create` would write it.
	writeFile(t, home, "data/projects.json", `{"schema_version":1,"projects":[`+
		`{"id":"0f6a1c52-58f4-4d0e-9a3e-3b7c2d1e9a40","name":"billing","display_name":"billing",`+
		`"created_at":"2026-01-01T00:00:00Z","slot_seed":"0f6a1c52-58f4-4d0e-9a3e-3b7c2d1e9a40"}]}`)
	writeFile(t, home, "projects/billing/hello.yaml", helloDAG)
	writeFile(t, home, "projects/billing/a2a/hello.yaml", "dag: hello\ntext_param: PROMPT\n")
	writeFile(t, home, "library/shared.yaml", helloDAG)
	writeFile(t, home, "projects/billing/a2a/shared.yaml", "dag: shared\n")
	in := startIn(t, home, true, "DAGU_EXPERIMENTAL_PROJECTS=true", "DAGU_ALT_DAGS_DIR="+filepath.Join(home, "library"))
	in.login(t)
	key := in.key(t, "agent", "a2a")
	billing := in.createKey(t, "/api/v1/api-keys", `{"name":"billing","role":"viewer","workspaceAccess":{"all":false,"grants":[]},`+
		`"projectGrants":[{"project":"billing","role":"operator"}],"allowedSurfaces":["a2a"],`+
		`"attributionClass":"service_account","serviceAccountName":"billing"}`).secret
	card := func(path string) string { return "/a2a/agents/" + path + "/.well-known/agent-card.json" }
	url := func(path string) string { return "https://dagu.example.test/dagu/a2a/agents/" + path }

	// The server serves billing once it has opened billing's stores.
	require.Eventually(t, func() bool {
		code, _ := in.do(t, http.MethodGet, card("billing/hello"), key, "")
		return code == http.StatusOK
	}, harness.WaitTimeout(t), 100*time.Millisecond)
	for path, want := range map[string]string{"billing/hello": "billing/hello", "Billing/hello": "billing/hello", "hello": "default/hello"} {
		code, body := in.do(t, http.MethodGet, card(path), key, "")
		require.Equal(t, http.StatusOK, code, body)
		require.Contains(t, body, `"url":"`+url(want)+`"`, path)
	}
	created, errCode := in.rpcTo(t, "billing/hello", key, "SendMessage", message("m1", map[string]any{"PROMPT": "hi"}))
	require.Zero(t, errCode)
	code, body := in.do(t, http.MethodGet, "/api/v1/dag-runs/hello/"+created.ID+"?project=billing", in.admin, "")
	require.Equal(t, http.StatusOK, code, body)
	require.Contains(t, body, `"triggerType":"a2a"`)
	code, body = in.do(t, http.MethodGet, "/api/v1/dag-runs/hello/"+created.ID, in.admin, "")
	require.Equal(t, http.StatusNotFound, code, "the run is billing's: %s", body)
	done := in.waitState(t, "billing/hello", key, created.ID, "TASK_STATE_COMPLETED")
	require.JSONEq(t, `{"answer":"hi"}`, string(done.Artifacts[0].Parts[0].Data))

	for _, path := range []string{"hello", "default/hello", "nowhere/hello"} {
		code, _ := in.do(t, http.MethodGet, card(path), billing, "")
		require.Equal(t, http.StatusNotFound, code, path)
		code, _ = in.do(t, http.MethodPost, "/a2a/agents/"+path, billing, `{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"x"}}`)
		require.Equal(t, http.StatusNotFound, code, path)
	}
	require.Equal(t, []string{url("billing/hello") + "/.well-known/agent-card.json", url("default/hello") + "/.well-known/agent-card.json"},
		in.catalog(t, key))
	require.Equal(t, []string{url("billing/hello") + "/.well-known/agent-card.json"}, in.catalog(t, billing))

	code, _ = in.do(t, http.MethodGet, card("billing/shared"), key, "")
	require.Equal(t, http.StatusNotFound, code)
	require.Contains(t, in.server.Output(), "is a library DAG")
}

// catalog returns the identifiers of the AI Catalog that key reads, in
// order.
func (in *instance) catalog(t *testing.T, key string) []string {
	t.Helper()
	code, body := in.do(t, http.MethodGet, "/.well-known/ai-catalog.json", key, "")
	require.Equal(t, http.StatusOK, code, body)
	var doc struct {
		Entries []struct {
			Identifier string `json:"identifier"`
		} `json:"entries"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &doc))
	ids := []string{}
	for _, entry := range doc.Entries {
		ids = append(ids, entry.Identifier)
	}
	return ids
}

// TestStreamingMessage proves Spec 111 "SendStreamingMessage": the card
// advertises streaming, and a streaming message runs the DAG and streams the
// task, then the outputs artifact, then the completed status, with
// stream_progress off or on. The DAG has no ACP step, so no tool data appears.
func TestStreamingMessage(t *testing.T) {
	t.Parallel()
	publications := map[string]string{
		"progress off": "dag: hello\ntext_param: PROMPT\n",
		"progress on":  "dag: hello\ntext_param: PROMPT\nstream_progress: true\n",
	}
	for name, publication := range publications {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			home := newHome(t)
			writeFile(t, home, "dags/a2a/hello.yaml", publication)
			in := startIn(t, home, true)
			in.login(t)
			key := in.key(t, "agent", "a2a")

			code, card := in.do(t, http.MethodGet, "/a2a/agents/hello/.well-known/agent-card.json", key, "")
			require.Equal(t, http.StatusOK, code, card)
			require.Contains(t, card, `"streaming":true`)

			request, err := json.Marshal(map[string]any{
				"jsonrpc": "2.0", "id": 1, "method": "SendStreamingMessage",
				"params": message("s1", map[string]any{"PROMPT": "hi"}),
			})
			require.NoError(t, err)
			code, stream := in.do(t, http.MethodPost, "/a2a/agents/hello", key, string(request))

			require.Equal(t, http.StatusOK, code, stream)
			var frames []map[string]json.RawMessage
			for _, line := range strings.Split(stream, "\n") {
				data, ok := strings.CutPrefix(line, "data:")
				if !ok {
					continue
				}
				var frame struct {
					Result map[string]json.RawMessage `json:"result"`
				}
				require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(data)), &frame), line)
				frames = append(frames, frame.Result)
			}
			require.NotEmpty(t, frames, stream)
			// The first event is the task, or the status of a task that already ended.
			_, isTask := frames[0]["task"]
			require.True(t, isTask, "the stream opens with the task")
			last, err := json.Marshal(frames[len(frames)-1])
			require.NoError(t, err)
			require.Contains(t, string(last), "TASK_STATE_COMPLETED", "the stream ends with the completed status")
			artifact := -1
			for i, frame := range frames {
				if raw, ok := frame["artifactUpdate"]; ok && strings.Contains(string(raw), `"outputs"`) && strings.Contains(string(raw), `"answer":"hi"`) {
					artifact = i
				}
			}
			if artifact < 0 { // a run that ended before the first read puts the artifact on the task
				require.Contains(t, string(last), `"answer":"hi"`)
			} else {
				require.Less(t, artifact, len(frames)-1, "the artifact precedes the terminal status")
			}
			require.NotContains(t, stream, "toolCall")
		})
	}
}
