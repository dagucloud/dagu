// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package a2ainbound

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/dagucloud/dagu/v3/internal/a2apub"
	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/go-chi/chi/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var alice = Subject{Type: "user", ID: "alice"}

// fakeBackend keeps runs in memory and applies the rules the real backend
// applies: owner match, duplicate by run ID, retirement.
type fakeBackend struct {
	mu       sync.Mutex
	mayRun   bool
	runs     map[string]*fakeRun
	admitted int
	status   ir.Status
	audits   []string
	// flipAt, when set, makes Run answer the status only from that time on and
	// Queued before.
	flipAt time.Time
	busy   bool
	// script, when set, answers the successive reads of a run; the last
	// state repeats.
	script []fakeState
	reads  int
	// endOnCancel, when set, is the status a cancel leaves in place of
	// Aborted: the run ended on its own after the cancel's last check.
	endOnCancel ir.Status
	// earlierCopy, when set, makes Admit find a run under the ID the message
	// got the day before, as for a copy sent the next day.
	earlierCopy bool
	admissions  []Admission
}

// fakeState is one scripted read of a run: its status and the status and tool
// snapshots of its one node.
type fakeState struct {
	status ir.Status
	node   ir.NodeStatus
	tools  []ir.ToolProgress
}

type fakeRun struct {
	subject Subject
	params  string
	status  ir.Status
}

func newBackend() *fakeBackend {
	return &fakeBackend{mayRun: true, runs: map[string]*fakeRun{}, status: ir.Queued}
}

func (b *fakeBackend) MayRun(context.Context, a2apub.Entry) bool { return b.mayRun }

func (b *fakeBackend) Admit(_ context.Context, e a2apub.Entry, adm Admission) (string, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.admissions = append(b.admissions, adm)
	if _, ok := b.runs[adm.EarlierRunID]; b.earlierCopy && !ok {
		b.runs[adm.EarlierRunID] = &fakeRun{subject: adm.Subject, params: adm.Params, status: b.status}
	}
	for _, id := range []string{adm.EarlierRunID, adm.RunID} {
		if run, ok := b.runs[id]; ok {
			if run.params != adm.Params {
				return "", ErrParamsConflict
			}
			return id, nil
		}
	}
	if e.Retired {
		return "", ErrRetired
	}
	if b.busy {
		return "", ErrBusy
	}
	if strings.Contains(adm.Params, "bad") {
		return "", ErrInvalidParams
	}
	b.admitted++
	b.runs[adm.RunID] = &fakeRun{subject: adm.Subject, params: adm.Params, status: b.status}
	return adm.RunID, nil
}

func (b *fakeBackend) Run(ctx context.Context, _ a2apub.Entry, id string, access Access) (*Run, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	subject, _ := SubjectFrom(ctx)
	run, ok := b.runs[id]
	if !ok || run.subject != subject || (access == AccessExecute && !b.mayRun) {
		return nil, ErrTaskNotFound
	}
	if time.Now().Before(b.flipAt) {
		return &Run{Status: &ir.DAGRunStatus{DAGRunID: id, Status: ir.Queued}}, nil
	}
	if len(b.script) > 0 {
		state := b.script[min(b.reads, len(b.script)-1)]
		b.reads++
		return &Run{Status: &ir.DAGRunStatus{DAGRunID: id, Status: state.status,
			Nodes: []*ir.Node{{Status: state.node, ToolProgress: state.tools}}}}, nil
	}
	return &Run{Status: &ir.DAGRunStatus{DAGRunID: id, Status: run.status}}, nil
}

func (b *fakeBackend) Cancel(ctx context.Context, e a2apub.Entry, id string) error {
	run, err := b.Run(ctx, e, id, AccessExecute)
	if err != nil {
		return err
	}
	// As REST, a run that is still starting can be neither dequeued nor stopped.
	if run.Status.Status.IsTerminal() || run.Status.Status == ir.NotStarted {
		return ErrNotCancelable
	}
	b.mu.Lock()
	b.runs[id].status = cmp.Or(b.endOnCancel, ir.Aborted)
	b.mu.Unlock()
	return nil
}

func (b *fakeBackend) Audit(_ context.Context, action string, _ a2apub.Entry, id string) {
	b.mu.Lock()
	b.audits = append(b.audits, action+":"+id)
	b.mu.Unlock()
}

// oneNamespace serves the agents of one namespace at the paths that name no
// namespace.
type oneNamespace struct{ Namespace }

func (p oneNamespace) Get(_ context.Context, name string) (Namespace, error) {
	if name != "" {
		return Namespace{}, ErrAgentNotFound
	}
	return p.Namespace, nil
}

func (p oneNamespace) List(context.Context) ([]Namespace, error) {
	return []Namespace{p.Namespace}, nil
}

type rig struct {
	backend *fakeBackend
	srv     *httptest.Server
	dir     string
	agents  *Server
}

func newRig(t *testing.T, maxWait time.Duration) *rig {
	t.Helper()
	dir := t.TempDir()
	publish := func(name, body string) {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
		old := time.Now().Add(-time.Hour)
		require.NoError(t, os.Chtimes(path, old, old))
	}
	publish("incident.yaml", "dag: incident\ntext_param: PROMPT\n")
	publish("old.yaml", "dag: legacy\nretired: true\n")
	// Like the DAG store, the resolver fails once ctx has ended.
	resolve := func(ctx context.Context, name string) (*ir.DAG, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return &ir.DAG{Name: name, Location: "/d/" + name + ".yaml", ParamDefs: []ir.ParamDef{{Name: "PROMPT", Required: true}},
			Outputs: map[string]ir.DAGOutput{"summary": {Step: "s", Output: "summary"}}}, nil
	}
	backend := newBackend()
	agents := &Server{
		Namespaces: oneNamespace{Namespace{Registry: a2apub.New(dir, resolve, nil), Backend: backend}}, MaxWait: maxWait,
		AgentURL: func(_, id string) string { return "https://dagu.example.com/base/a2a/agents/" + id },
	}
	r := chi.NewRouter()
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
			who := alice
			if h := req.Header.Get("X-Test-Subject"); h != "" {
				who = Subject{Type: "user", ID: h}
			}
			next.ServeHTTP(w, req.WithContext(WithSubject(req.Context(), who)))
		})
	})
	r.Get("/.well-known/ai-catalog.json", agents.Catalog)
	r.Get("/a2a/agents/{id}/.well-known/agent-card.json", agents.Card)
	r.Post("/a2a/agents/{id}", agents.Message)
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return &rig{backend: backend, srv: srv, dir: dir, agents: agents}
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (g *rig) call(t *testing.T, agent, subject, method string, params any) rpcResponse {
	t.Helper()
	out, err := g.callErr(agent, subject, method, params)
	require.NoError(t, err)
	return out
}

// callErr is call without test assertions, for use off the test goroutine.
func (g *rig) callErr(agent, subject, method string, params any) (rpcResponse, error) {
	var out rpcResponse
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		return out, err
	}
	req, err := http.NewRequest(http.MethodPost, g.srv.URL+"/a2a/agents/"+agent, bytes.NewReader(body))
	if err != nil {
		return out, err
	}
	req.Header.Set("X-Test-Subject", subject)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return out, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return out, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return out, json.NewDecoder(resp.Body).Decode(&out)
}

func (g *rig) post(t *testing.T, agent, subject string, body []byte) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, g.srv.URL+"/a2a/agents/"+agent, bytes.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("X-Test-Subject", subject)
	resp, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	return resp
}

func send(id string, data map[string]any, immediate bool) map[string]any {
	return map[string]any{
		"message":       map[string]any{"messageId": id, "role": "ROLE_USER", "parts": []any{map[string]any{"data": data, "mediaType": "application/json"}}},
		"configuration": map[string]any{"returnImmediately": immediate},
	}
}

func taskOf(t *testing.T, r rpcResponse) (id, state string) {
	t.Helper()
	require.Nil(t, r.Error, "%+v", r.Error)
	var out struct {
		Task struct {
			ID     string `json:"id"`
			Status struct {
				State string `json:"state"`
			} `json:"status"`
		} `json:"task"`
		ID     string `json:"id"`
		Status struct {
			State string `json:"state"`
		} `json:"status"`
	}
	require.NoError(t, json.Unmarshal(r.Result, &out))
	if out.Task.ID != "" {
		return out.Task.ID, out.Task.Status.State
	}
	return out.ID, out.Status.State
}

func TestSendMessageAndReplay(t *testing.T) {
	g := newRig(t, time.Second)
	before := time.Now()
	first := g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "hi"}, true))
	id, state := taskOf(t, first)
	// The call can cross midnight, which changes the ID.
	assert.Contains(t, []string{RunID(alice, "m1", before), RunID(alice, "m1", time.Now())}, id)
	assert.Equal(t, "TASK_STATE_SUBMITTED", state)

	again := g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "hi"}, true))
	id2, _ := taskOf(t, again)
	assert.Equal(t, id, id2)
	assert.Equal(t, 1, g.backend.admitted)
	assert.Equal(t, []string{"a2a_send_message:" + id, "a2a_send_message:" + id}, g.backend.audits)

	conflict := g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "other"}, true))
	require.NotNil(t, conflict.Error)
	assert.Equal(t, -32602, conflict.Error.Code)
	assert.Equal(t, 1, g.backend.admitted)

	fresh := g.call(t, "incident", "", "SendMessage", send("m2", map[string]any{"PROMPT": "hi"}, true))
	id3, _ := taskOf(t, fresh)
	assert.NotEqual(t, id, id3)
}

// A copy of a message that arrives the day after it gets the task of the
// first one: the handler gives Admit the ID the message got the day before.
func TestSendMessageCopyFromTheDayBefore(t *testing.T) {
	g := newRig(t, time.Second)
	g.backend.earlierCopy = true
	before := time.Now()
	id, _ := taskOf(t, g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "hi"}, true)))

	require.Len(t, g.backend.admissions, 1)
	adm := g.backend.admissions[0]
	assert.Equal(t, adm.EarlierRunID, id)
	assert.Zero(t, g.backend.admitted)
	assert.NotEqual(t, adm.RunID, adm.EarlierRunID)
	// The call can cross midnight, which changes the day before.
	dayBefore := []string{RunID(alice, "m1", before.AddDate(0, 0, -1)), RunID(alice, "m1", time.Now().AddDate(0, 0, -1))}
	assert.Contains(t, dayBefore, adm.EarlierRunID)
}

func TestSendMessageErrors(t *testing.T) {
	g := newRig(t, time.Second)
	invalid := g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"bad": 1}, true))
	require.NotNil(t, invalid.Error)
	assert.Equal(t, -32602, invalid.Error.Code)

	retired := g.call(t, "old", "", "SendMessage", send("m1", map[string]any{"PROMPT": "x"}, true))
	require.NotNil(t, retired.Error)
	assert.Equal(t, -32004, retired.Error.Code)

	cont := send("m1", map[string]any{"PROMPT": "x"}, true)
	cont["message"].(map[string]any)["taskId"] = "t1"
	continued := g.call(t, "incident", "", "SendMessage", cont)
	require.NotNil(t, continued.Error)
	assert.Equal(t, -32004, continued.Error.Code)
	assert.Zero(t, g.backend.admitted)
}

func TestBlockingWaitIsBounded(t *testing.T) {
	g := newRig(t, 300*time.Millisecond)
	start := time.Now()
	_, state := taskOf(t, g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "x"}, false)))
	assert.Equal(t, "TASK_STATE_SUBMITTED", state)
	assert.GreaterOrEqual(t, time.Since(start), 300*time.Millisecond)
	assert.Less(t, time.Since(start), 3*time.Second)
}

// The answer at the limit reads the run once more, so a run that ended since
// the last poll is not reported as queued.
func TestBlockingWaitRefreshesAtLimit(t *testing.T) {
	// Polls fall at 0, 0.1, 0.3, and 0.7 s; the run ends at 0.85 s and the limit
	// is 1 s, so only the read at the limit sees it.
	g := newRig(t, time.Second)
	g.backend.status = ir.Succeeded
	g.backend.flipAt = time.Now().Add(850 * time.Millisecond)
	_, state := taskOf(t, g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "x"}, false)))
	assert.Equal(t, "TASK_STATE_COMPLETED", state)
}

func TestBusyServiceAgentIsUnsupported(t *testing.T) {
	g := newRig(t, time.Second)
	g.backend.busy = true
	out := g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "x"}, true))
	requireErr(t, out, -32004)
}

func TestBlockingWaitEndsOnTerminal(t *testing.T) {
	g := newRig(t, 10*time.Second)
	g.backend.status = ir.Succeeded
	start := time.Now()
	_, state := taskOf(t, g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "x"}, false)))
	assert.Equal(t, "TASK_STATE_COMPLETED", state)
	assert.Less(t, time.Since(start), 2*time.Second)
}

func TestConcurrentDuplicatesAdmitOnce(t *testing.T) {
	g := newRig(t, time.Second)
	var wg sync.WaitGroup
	replies := make([]rpcResponse, 8)
	errs := make([]error, 8)
	start := make(chan struct{})
	for i := range replies {
		wg.Go(func() {
			<-start
			replies[i], errs[i] = g.callErr("incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "x"}, true))
		})
	}
	close(start)
	wg.Wait()
	assert.Equal(t, 1, g.backend.admitted)
	first, _ := taskOf(t, replies[0])
	for i := range replies {
		require.NoError(t, errs[i])
		id, _ := taskOf(t, replies[i])
		assert.Equal(t, first, id)
	}
}

func TestGetAndCancelTask(t *testing.T) {
	g := newRig(t, time.Second)
	id, _ := taskOf(t, g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "x"}, true)))

	_, state := taskOf(t, g.call(t, "incident", "", "GetTask", map[string]any{"id": id}))
	assert.Equal(t, "TASK_STATE_SUBMITTED", state)

	other := g.call(t, "incident", "bob", "GetTask", map[string]any{"id": id})
	require.NotNil(t, other.Error)
	assert.Equal(t, -32001, other.Error.Code)
	otherCancel := g.call(t, "incident", "bob", "CancelTask", map[string]any{"id": id})
	require.NotNil(t, otherCancel.Error)
	assert.Equal(t, -32001, otherCancel.Error.Code)

	_, state = taskOf(t, g.call(t, "incident", "", "CancelTask", map[string]any{"id": id}))
	assert.Equal(t, "TASK_STATE_CANCELED", state)
	assert.Contains(t, g.backend.audits, "a2a_cancel_task:"+id)

	terminal := g.call(t, "incident", "", "CancelTask", map[string]any{"id": id})
	require.NotNil(t, terminal.Error)
	assert.Equal(t, -32002, terminal.Error.Code)

	missing := g.call(t, "incident", "", "GetTask", map[string]any{"id": "nope"})
	require.NotNil(t, missing.Error)
	assert.Equal(t, -32001, missing.Error.Code)
}

// A run that completes after the cancel's last check is answered as a task
// that cannot be canceled, and no cancellation is audited.
func TestCancelOfARunThatEndsMeanwhile(t *testing.T) {
	g := newRig(t, time.Second)
	g.backend.endOnCancel = ir.Succeeded
	id, _ := taskOf(t, g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "x"}, true)))

	requireErr(t, g.call(t, "incident", "", "CancelTask", map[string]any{"id": id}), -32002)
	assert.NotContains(t, g.backend.audits, "a2a_cancel_task:"+id)
}

// The SDK cannot decode a part with no content or with two kinds of content;
// the answer is still InvalidParamsError, not a parse error.
func TestUndecodablePartIsInvalidParams(t *testing.T) {
	g := newRig(t, time.Second)
	for name, part := range map[string]any{
		"empty": map[string]any{},
		"two":   map[string]any{"text": "x", "data": map[string]any{"PROMPT": "x"}},
	} {
		msg := map[string]any{"message": map[string]any{"messageId": "m1", "role": "ROLE_USER", "parts": []any{part}}}
		out := g.call(t, "incident", "", "SendMessage", msg)
		require.NotNil(t, out.Error, name)
		assert.Equal(t, -32602, out.Error.Code, name)
	}
	assert.Zero(t, g.backend.admitted)
}

// A run that is still starting cannot be canceled yet, as on REST.
func TestCancelOfAStartingRunIsRefused(t *testing.T) {
	g := newRig(t, time.Second)
	g.backend.status = ir.NotStarted
	id, _ := taskOf(t, g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "x"}, true)))

	requireErr(t, g.call(t, "incident", "", "CancelTask", map[string]any{"id": id}), -32002)
	assert.NotContains(t, g.backend.audits, "a2a_cancel_task:"+id)
}

func TestGetTaskNeedsNoExecute(t *testing.T) {
	g := newRig(t, time.Second)
	id, _ := taskOf(t, g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "x"}, true)))
	g.backend.mayRun = false
	_, state := taskOf(t, g.call(t, "incident", "", "GetTask", map[string]any{"id": id}))
	assert.Equal(t, "TASK_STATE_SUBMITTED", state)
	cancel := g.call(t, "incident", "", "CancelTask", map[string]any{"id": id})
	require.NotNil(t, cancel.Error)
	assert.Equal(t, -32001, cancel.Error.Code)
}

func TestUnsupportedMethods(t *testing.T) {
	g := newRig(t, time.Second)
	for _, method := range []string{"ListTasks", "GetExtendedAgentCard", "CreateTaskPushNotificationConfig",
		"GetTaskPushNotificationConfig", "ListTaskPushNotificationConfigs", "DeleteTaskPushNotificationConfig"} {
		out := g.call(t, "incident", "", method, map[string]any{"id": "x"})
		require.NotNil(t, out.Error, method)
		assert.Equal(t, -32004, out.Error.Code, method)
	}
	// Params may be omitted; the answer is still the method's own.
	for method, code := range map[string]int{"GetExtendedAgentCard": -32004, "ListTasks": -32004, "GetTask": -32602, "SubscribeToTask": -32602, "CancelTask": -32602} {
		out := g.rawCall(t, `{"jsonrpc":"2.0","id":1,"method":"`+method+`"}`)
		require.NotNil(t, out.Error, method)
		assert.Equal(t, code, out.Error.Code, method)
	}
}

func TestEndpointStatus(t *testing.T) {
	g := newRig(t, time.Second)
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"x"}}`)

	resp := g.post(t, "missing", "", body)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)

	send := []byte(`{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{}}`)
	g.backend.mayRun = false
	resp = g.post(t, "incident", "", send)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	g.backend.mayRun = true

	// Without permission to run the agent, a batch or a malformed body is
	// answered like a message: as if the agent did not exist.
	g.backend.mayRun = false
	for _, raw := range []string{
		`[{"jsonrpc":"2.0","id":1,"method":"SendMessage"}]`, `{not json`,
		`{"method":"GetTask","id":1,"params":{"id":"x"}}`,
		`{"jsonrpc":"2.0","method":"CancelTask","params":{"id":"x"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":"x"}`,
	} {
		resp = g.post(t, "incident", "", []byte(raw))
		_ = resp.Body.Close()
		assert.Equal(t, http.StatusNotFound, resp.StatusCode, raw)
	}
	g.backend.mayRun = true

	huge := bytes.Repeat([]byte("a"), MaxBodyBytes+1)
	g.backend.mayRun = false
	resp = g.post(t, "incident", "", huge)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusNotFound, resp.StatusCode, "an oversized body does not reveal an agent the caller may not run")
	g.backend.mayRun = true
	resp = g.post(t, "incident", "", huge)
	_ = resp.Body.Close()
	assert.Equal(t, http.StatusRequestEntityTooLarge, resp.StatusCode)
	assert.Zero(t, g.backend.admitted)

	// A null id is a valid request id.
	empty := g.rawCall(t, `{"jsonrpc":"2.0","id":null,"method":"SendMessage","params":{"message":{"messageId":"m1","role":"ROLE_USER","parts":[{}]}}}`)
	requireErr(t, empty, -32602)
	id, _ := taskOf(t, g.rawCall(t, `{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"message":{"messageId":"m1","role":"ROLE_USER","parts":[{"data":{"PROMPT":"x"}}]},"configuration":{"returnImmediately":true}}}`))
	g.backend.mayRun = false
	got, _ := taskOf(t, g.rawCall(t, fmt.Sprintf(`{"jsonrpc":"2.0","id":null,"method":"GetTask","params":{"id":%q}}`, id)))
	assert.Equal(t, id, got)
}

// stream calls a streaming method of the incident agent and decodes the
// JSON-RPC answer of each event of its stream.
func (g *rig) stream(t *testing.T, subject, method string, params any) []rpcResponse {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	require.NoError(t, err)
	resp := g.post(t, "incident", subject, body)
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var events []rpcResponse
	scanner := bufio.NewScanner(resp.Body)
	for scanner.Scan() {
		data, ok := strings.CutPrefix(scanner.Text(), "data:")
		if !ok {
			continue
		}
		var event rpcResponse
		require.NoError(t, json.Unmarshal([]byte(data), &event), data)
		events = append(events, event)
	}
	require.NoError(t, scanner.Err())
	return events
}

// The owner of a task follows it with SubscribeToTask, also without
// permission to run the agent, until the wait limit. Another subject finds no
// task, and a terminal task has nothing to stream.
func TestSubscribeToTask(t *testing.T) {
	g := newRig(t, 200*time.Millisecond)
	id, _ := taskOf(t, g.call(t, "incident", "", "SendMessage", send("m1", map[string]any{"PROMPT": "x"}, true)))
	g.backend.mayRun = false

	events := g.stream(t, "", "SubscribeToTask", map[string]any{"id": id})
	require.Len(t, events, 1)
	got, state := taskOf(t, events[0])
	assert.Equal(t, id, got)
	assert.Equal(t, "TASK_STATE_SUBMITTED", state)

	events = g.stream(t, "bob", "SubscribeToTask", map[string]any{"id": id})
	require.Len(t, events, 1)
	requireErr(t, events[0], -32001)

	g.backend.mu.Lock()
	g.backend.runs[id].status = ir.Succeeded
	g.backend.mu.Unlock()
	events = g.stream(t, "", "SubscribeToTask", map[string]any{"id": id})
	require.Len(t, events, 1)
	requireErr(t, events[0], -32004)
}

// rawCall posts body to the incident agent and decodes the JSON-RPC answer.
func (g *rig) rawCall(t *testing.T, body string) rpcResponse {
	t.Helper()
	resp := g.post(t, "incident", "", []byte(body))
	defer func() { _ = resp.Body.Close() }()
	require.Equal(t, http.StatusOK, resp.StatusCode)
	var out rpcResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&out))
	return out
}

func (g *rig) card(t *testing.T, agent string) (int, a2a.AgentCard) {
	t.Helper()
	resp, err := http.Get(g.srv.URL + "/a2a/agents/" + agent + "/.well-known/agent-card.json")
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	var card a2a.AgentCard
	if resp.StatusCode == http.StatusOK {
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&card))
	}
	return resp.StatusCode, card
}

func TestAgentCard(t *testing.T) {
	g := newRig(t, 30*time.Second)
	code, card := g.card(t, "incident")
	require.Equal(t, http.StatusOK, code)
	require.Len(t, card.SupportedInterfaces, 1)
	assert.Equal(t, "https://dagu.example.com/base/a2a/agents/incident", card.SupportedInterfaces[0].URL)
	assert.Equal(t, a2a.TransportProtocolJSONRPC, card.SupportedInterfaces[0].ProtocolBinding)
	assert.Equal(t, "1.0", string(card.SupportedInterfaces[0].ProtocolVersion))
	assert.Equal(t, []string{"application/json", "text/plain"}, card.DefaultInputModes)
	require.Len(t, card.Skills, 1)
	require.Len(t, card.Capabilities.Extensions, 1)
	ext := card.Capabilities.Extensions[0]
	assert.Equal(t, ExtensionURI, ext.URI)
	assert.EqualValues(t, 30, ext.Params["maxWaitSeconds"])
	assert.Equal(t, map[string]any{"summary": "json"}, ext.Params["outputs"], "an output with no step declaration is json")
	assert.Len(t, card.SecurityRequirements, 1)
	assert.NotEmpty(t, card.Version)

	g.backend.mayRun = false
	code, _ = g.card(t, "incident")
	assert.Equal(t, http.StatusNotFound, code)
	g.backend.mayRun = true

	code, _ = g.card(t, "old")
	assert.Equal(t, http.StatusNotFound, code, "retired")
	code, _ = g.card(t, "nope")
	assert.Equal(t, http.StatusNotFound, code)

	require.NoError(t, os.Remove(filepath.Join(g.dir, "incident.yaml")))
	code, _ = g.card(t, "incident")
	assert.Equal(t, http.StatusNotFound, code, "deleted file revokes the agent")
	out := g.post(t, "incident", "", []byte(`{"jsonrpc":"2.0","id":1,"method":"GetTask","params":{"id":"x"}}`))
	_ = out.Body.Close()
	assert.Equal(t, http.StatusNotFound, out.StatusCode)
}

func TestCardVersionChangesWithContract(t *testing.T) {
	g := newRig(t, time.Second)
	code, before := g.card(t, "incident")
	require.Equal(t, http.StatusOK, code)
	path := filepath.Join(g.dir, "incident.yaml")
	require.NoError(t, os.WriteFile(path, []byte("dag: incident\ntext_param: PROMPT\ndescription: changed\n"), 0o600))
	old := time.Now().Add(-time.Minute)
	require.NoError(t, os.Chtimes(path, old, old))
	code, after := g.card(t, "incident")
	require.Equal(t, http.StatusOK, code)
	assert.NotEqual(t, before.Version, after.Version)
}

func requireErr(t *testing.T, r rpcResponse, code int) {
	t.Helper()
	require.NotNil(t, r.Error)
	assert.Equal(t, code, r.Error.Code)
}
