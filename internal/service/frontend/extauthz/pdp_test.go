// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package extauthz

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/test/nettest"
)

// fakePDP is an AuthZEN PDP for tests. It allows the questions in allow,
// built by decisionKey, and records the requests it receives.
type fakePDP struct {
	t     *testing.T
	mu    sync.Mutex
	allow map[string]bool
	calls []string
	auth  []string
	// answer, when set, replaces the computed answer body.
	answer string
	status int
	delay  time.Duration
}

func newFakePDP(t *testing.T, allowed ...string) (*fakePDP, *httptest.Server) {
	t.Helper()
	pdp := &fakePDP{t: t, allow: map[string]bool{}}
	for _, a := range allowed {
		pdp.allow[a] = true
	}
	srv := httptest.NewServer(pdp)
	t.Cleanup(srv.Close)
	return pdp, srv
}

func decisionKey(subject string, action Action, resource Resource) string {
	return subject + "|" + string(action) + "|" + resource.Type + ":" + resource.ID
}

func (p *fakePDP) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p.mu.Lock()
	p.calls = append(p.calls, r.URL.Path)
	p.auth = append(p.auth, r.Header.Get("Authorization"))
	answer, status, delay := p.answer, p.status, p.delay
	p.mu.Unlock()

	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if answer != "" {
		_, _ = w.Write([]byte(answer))
		return
	}

	if r.URL.Path != evaluationPath {
		w.WriteHeader(http.StatusNotFound)
		return
	}
	var req evaluationRequest
	assert.NoError(p.t, json.NewDecoder(r.Body).Decode(&req))
	assert.Equal(p.t, SubjectTypeUser, req.Subject.Type)
	decision := p.allow[decisionKey(req.Subject.ID, Action(req.Action.Name), req.Resource)]
	_ = json.NewEncoder(w).Encode(map[string]any{"decision": decision})
}

func (p *fakePDP) set(answer string, status int, delay time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.answer, p.status, p.delay = answer, status, delay
}

func (p *fakePDP) callCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.calls)
}

var (
	alice       = Subject{Type: SubjectTypeUser, ID: "alice"}
	dailyReport = WorkflowResource(Workflow{Namespace: "default", Name: "daily-report"})
)

func workflow(name string) Resource {
	return WorkflowResource(Workflow{Namespace: "default", Name: name})
}

func TestEvaluateAllowAndDeny(t *testing.T) {
	t.Parallel()
	pdp, srv := newFakePDP(t, decisionKey("alice", ActionRunsStart, dailyReport))
	client := NewPDPClient(PDPConfig{BaseURL: srv.URL + "/", Token: "pdp-token", Timeout: time.Second})

	allowed, err := client.Evaluate(context.Background(), alice, ActionRunsStart, dailyReport)
	require.NoError(t, err)
	require.True(t, allowed)

	allowed, err = client.Evaluate(context.Background(), alice, ActionRunsStop, WorkflowResource(Workflow{Namespace: "default", Name: "daily-report", RunID: "r1"}))
	require.NoError(t, err)
	require.False(t, allowed)

	pdp.mu.Lock()
	defer pdp.mu.Unlock()
	require.Equal(t, []string{evaluationPath, evaluationPath}, pdp.calls)
	require.Equal(t, []string{"Bearer pdp-token", "Bearer pdp-token"}, pdp.auth)
}

// Policies match on the request the PDP receives, so its shape is part of
// the contract.
func TestEvaluateRequestBody(t *testing.T) {
	t.Parallel()
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ = io.ReadAll(r.Body)
		_, _ = w.Write([]byte(`{"decision":true}`))
	}))
	t.Cleanup(srv.Close)
	client := NewPDPClient(PDPConfig{BaseURL: srv.URL, Timeout: time.Second})

	run := WorkflowResource(Workflow{Namespace: "analytics", Name: "etl", Library: true, RunID: "r1"})
	_, err := client.Evaluate(context.Background(), alice, ActionRunsStop, run)
	require.NoError(t, err)
	require.JSONEq(t, `{
		"subject": {"type": "user", "id": "alice"},
		"action": {"name": "runs.stop"},
		"resource": {
			"type": "workflow",
			"id": "analytics/etl",
			"properties": {"namespace": "analytics", "name": "etl", "library": true, "run_id": "r1"}
		}
	}`, string(body))
}

func TestEvaluateFailsOnBadAnswers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		answer string
		status int
		delay  time.Duration
	}{
		{name: "Timeout", delay: time.Second},
		{name: "ServerError", status: http.StatusInternalServerError},
		{name: "Unauthorized", status: http.StatusUnauthorized},
		{name: "NotJSON", answer: "allow"},
		{name: "MissingDecision", answer: `{"context":{}}`},
		{name: "StringDecision", answer: `{"decision":"true"}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			pdp, srv := newFakePDP(t, decisionKey("alice", ActionRunsStart, dailyReport))
			pdp.set(tt.answer, tt.status, tt.delay)
			client := NewPDPClient(PDPConfig{BaseURL: srv.URL, Timeout: 50 * time.Millisecond})

			allowed, err := client.Evaluate(context.Background(), alice, ActionRunsStart, dailyReport)
			require.Error(t, err)
			require.False(t, allowed)
		})
	}

	t.Run("Unreachable", func(t *testing.T) {
		t.Parallel()
		client := NewPDPClient(PDPConfig{BaseURL: "http://" + nettest.RefusedAddr, Timeout: time.Second})
		_, err := client.Evaluate(context.Background(), alice, ActionRunsStart, dailyReport)
		require.Error(t, err)
	})
}

// A redirect would resend the PDP token to another URL, so the client
// treats it as a failure instead of following it.
func TestEvaluateRefusesRedirect(t *testing.T) {
	t.Parallel()
	target, targetSrv := newFakePDP(t, decisionKey("alice", ActionRunsStart, dailyReport))
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, targetSrv.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	client := NewPDPClient(PDPConfig{BaseURL: redirect.URL, Token: "pdp-token", Timeout: time.Second})

	allowed, err := client.Evaluate(context.Background(), alice, ActionRunsStart, dailyReport)
	require.ErrorContains(t, err, "HTTP 307")
	require.False(t, allowed)
	require.Zero(t, target.callCount(), "the redirect target never receives the PDP token")
}

// Every API request asks the PDP, so a burst of concurrent evaluations must
// reuse the connections of the previous burst instead of dialing again.
func TestEvaluateReusesConnections(t *testing.T) {
	t.Parallel()
	const concurrent = 8
	var hits, dials atomic.Int32
	releases := [2]chan struct{}{make(chan struct{}), make(chan struct{})}
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		// Hold each burst until all of its requests are in flight, so each
		// request needs a connection of its own. The test context ends
		// before srv.Close, so a failed request cannot hang cleanup.
		n := hits.Add(1)
		release := releases[(n-1)/concurrent]
		if n%concurrent == 0 {
			close(release)
		}
		select {
		case <-release:
		case <-t.Context().Done():
			return
		}
		_, _ = w.Write([]byte(`{"decision":true}`))
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			dials.Add(1)
		}
	}
	srv.Start()
	t.Cleanup(srv.Close)
	client := NewPDPClient(PDPConfig{BaseURL: srv.URL, Timeout: 10 * time.Second})

	burst := func() {
		var wg sync.WaitGroup
		for i := range concurrent {
			wg.Go(func() {
				_, err := client.Evaluate(context.Background(), alice, ActionWorkflowsRead, workflow(strconv.Itoa(i)))
				assert.NoError(t, err)
			})
		}
		wg.Wait()
	}
	burst()
	require.Equal(t, int32(concurrent), dials.Load())
	burst()
	require.Equal(t, int32(concurrent), dials.Load(), "the second burst reuses idle connections")
}

func TestEvaluateCache(t *testing.T) {
	t.Parallel()
	pdp, srv := newFakePDP(t, decisionKey("alice", ActionWorkflowsRead, workflow("a")))
	now := testNow
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	client := NewPDPClient(PDPConfig{BaseURL: srv.URL, Timeout: time.Second, CacheTTL: 5 * time.Second, Now: clock})
	ctx := context.Background()

	for range 3 {
		allowed, err := client.Evaluate(ctx, alice, ActionWorkflowsRead, workflow("a"))
		require.NoError(t, err)
		require.True(t, allowed)
		allowed, err = client.Evaluate(ctx, alice, ActionWorkflowsRead, workflow("b"))
		require.NoError(t, err)
		require.False(t, allowed)
	}
	require.Equal(t, 2, pdp.callCount(), "positive and negative decisions are cached")

	mu.Lock()
	now = now.Add(5 * time.Second)
	mu.Unlock()
	_, err := client.Evaluate(ctx, alice, ActionWorkflowsRead, workflow("a"))
	require.NoError(t, err)
	require.Equal(t, 3, pdp.callCount(), "an expired decision is asked again")
}

func TestEvaluateErrorsAreNotCached(t *testing.T) {
	t.Parallel()
	pdp, srv := newFakePDP(t, decisionKey("alice", ActionWorkflowsRead, workflow("a")))
	pdp.set("", http.StatusBadGateway, 0)
	client := NewPDPClient(PDPConfig{BaseURL: srv.URL, Timeout: time.Second, CacheTTL: time.Minute})

	_, err := client.Evaluate(context.Background(), alice, ActionWorkflowsRead, workflow("a"))
	require.Error(t, err)

	pdp.set("", 0, 0)
	allowed, err := client.Evaluate(context.Background(), alice, ActionWorkflowsRead, workflow("a"))
	require.NoError(t, err)
	require.True(t, allowed)
}
