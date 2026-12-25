// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	api "github.com/dagucloud/dagu/v2/api/v1"
	"github.com/dagucloud/dagu/v2/internal/cmn/config"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/opencodehost"
	"github.com/dagucloud/dagu/v2/internal/service/frontend"
	apiv1 "github.com/dagucloud/dagu/v2/internal/service/frontend/api/v1"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

// askingAgent is an OpenCode server. Each of its sessions asks one question, and is
// done once it has the answer.
type askingAgent struct {
	mu       sync.Mutex
	sessions int
	asked    map[string]string // The prompt of each session that waits for its answer.
	replied  map[string]string // The prompt of each session that has it.
	answers  []string
	streams  map[chan string]bool
}

func newAskingAgent(t *testing.T) (*askingAgent, *opencodehost.Host) {
	t.Helper()
	agent := &askingAgent{asked: map[string]string{}, replied: map[string]string{}, streams: map[chan string]bool{}}
	server := httptest.NewServer(agent)
	t.Cleanup(server.Close)
	executable := filepath.Join(t.TempDir(), "opencode")
	script := fmt.Sprintf("#!/bin/sh\necho 'opencode server listening on %s'\nexec sleep 600\n", server.URL)
	require.NoError(t, os.WriteFile(executable, []byte(script), 0700)) //nolint:gosec // The host runs the script.
	host := opencodehost.New(t.Context(), config.OpenCodeConfig{Executable: executable})
	t.Cleanup(func() { _ = host.Close(t.Context()) })
	return agent, host
}

func (a *askingAgent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	route := r.Method + " " + parts[0]
	if route == "GET event" {
		a.stream(w, r)
		return
	}
	var body struct {
		MessageID string     `json:"messageID"`
		Answers   [][]string `json:"answers"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case route == "GET global":
		a.reply(w, map[string]any{"healthy": true, "version": "1.0.0"})
	case route == "GET config":
		a.reply(w, map[string]any{"share": "disabled"})
	case route == "GET permission":
		a.reply(w, []any{})
	case len(parts) == 3 && parts[2] == "message":
		messages := []any{}
		if prompt := a.replied[parts[1]]; prompt != "" {
			messages = append(messages, map[string]any{
				"info":  map[string]any{"id": "reply", "role": "assistant", "parentID": prompt, "finish": "stop", "time": map[string]any{"completed": 1}},
				"parts": []any{map[string]any{"type": "text", "text": "Deployed"}},
			})
		}
		a.reply(w, messages)
	case r.URL.Path == "/session/status":
		a.reply(w, map[string]any{})
	case route == "GET question":
		questions := []any{}
		for session := range a.asked {
			questions = append(questions, question(session))
		}
		a.reply(w, questions)
	case route == "POST session" && len(parts) == 1:
		a.sessions++
		a.reply(w, map[string]any{"id": fmt.Sprintf("session-%d", a.sessions)})
	case route == "GET session":
		a.reply(w, map[string]any{"id": parts[1]})
	case len(parts) == 3 && parts[2] == "prompt_async":
		a.asked[parts[1]] = body.MessageID
		a.send("question.asked", question(parts[1]))
		w.WriteHeader(http.StatusNoContent)
	case route == "POST question":
		session := strings.TrimPrefix(parts[1], "ask-")
		a.replied[session] = a.asked[session]
		delete(a.asked, session)
		a.answers = append(a.answers, fmt.Sprintf("%s: %v", session, body.Answers))
		a.reply(w, true)
		a.send("session.idle", map[string]any{"sessionID": session})
	default:
		a.reply(w, true)
	}
}

func question(session string) map[string]any {
	return map[string]any{
		"id": "ask-" + session, "sessionID": session,
		"questions": []any{map[string]any{"question": "Which region?", "custom": true}},
	}
}

func (a *askingAgent) reply(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// send gives an event to every open stream. The caller holds the lock.
func (a *askingAgent) send(kind string, properties any) {
	event, _ := json.Marshal(map[string]any{"type": kind, "properties": properties})
	for stream := range a.streams {
		stream <- string(event)
	}
}

func (a *askingAgent) stream(w http.ResponseWriter, r *http.Request) {
	events := make(chan string, 100)
	a.mu.Lock()
	a.streams[events] = true
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		delete(a.streams, events)
		a.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.(http.Flusher).Flush()
	for {
		select {
		case event := <-events:
			_, _ = fmt.Fprintf(w, "data: %s\n\n", event)
			w.(http.Flusher).Flush()
		case <-r.Context().Done():
			return
		}
	}
}

// An agent goes on with its answer, or starts over, while another branch of the run
// runs: in the run, and in a child run that waits. Each answer reaches its session
// once.
func TestAnswerAgentWhileRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	agent, host := newAskingAgent(t)
	server := test.SetupServer(t, test.WithCaptureLoggingOutput(), test.WithServerOptions(frontend.WithAPIOption(apiv1.WithOpenCodeHost(host))))
	dir := decisionDir(t.TempDir())
	defer dir.touch(t, "long")
	const ask = `  - id: ask
    action: harness.run
    with:
      provider: opencode
      prompt: Deploy the service.
`
	run := startLiveRun(t, server, "agent-running", fmt.Sprintf(`type: graph
steps:
  - id: long
    run: while [ ! -f %[1]s/long ]; do sleep 0.05; done
%[2]s  - id: after_ask
    depends: ask
    run: echo after_ask >> %[1]s/runs
  - id: call
    action: dag.run
    with:
      dag: agent-child
---
name: agent-child
type: graph
steps:
%[2]s  - id: after
    depends: ask
    run: echo after_child >> %[1]s/runs
`, test.PosixQuote(string(dir)), ask))
	run.await(t, ir.NodeWaiting, "ask", "call")
	run.await(t, ir.NodeRunning, "long")

	child := run.child(t, 0, "call")
	session := func(childRunID string) *api.AgentSession {
		_, nodes := run.read(t, childRunID)
		return nodes["ask"].AgentSession
	}
	post := func(childRunID, action string, body any, want int) string {
		t.Helper()
		url := run.url()
		if childRunID != "" {
			url += "/sub-dag-runs/" + childRunID
		}
		return run.server.Client().Post(url+"/steps/ask/"+action, body).ExpectStatus(want).Send(t).Body
	}
	sessions := map[string]string{}
	for _, id := range []string{"", child} {
		first := session(id).SessionId
		require.Contains(t, post(id, "agent-session/restart", nil, http.StatusOK), `"generation":2`)
		require.Eventually(t, func() bool {
			current := session(id)
			return current.State == api.AgentSessionStateWaiting && *current.SessionId != *first
		}, 20*time.Second, 50*time.Millisecond)
		sessions[id] = *session(id).SessionId
		run.awaitIn(t, id, ir.NodeWaiting, "ask")
	}

	answer := func(id string, want int) string {
		t.Helper()
		body := map[string]any{"answers": [][]string{{"region of " + sessions[id]}}}
		return post(id, "agent-interactions/ask-"+sessions[id]+"/respond", body, want)
	}
	for _, id := range []string{"", child} {
		require.Contains(t, answer(id, http.StatusOK), `"resumed":true`)
		answer(id, http.StatusBadRequest)
	}
	run.await(t, ir.NodeSucceeded, "after_ask", "call")
	run.await(t, ir.NodeRunning, "long")
	dir.requireRan(t, "after_ask", "after_child")
	var want []string
	for _, session := range sessions {
		want = append(want, fmt.Sprintf("%[1]s: [[region of %[1]s]]", session))
	}
	agent.mu.Lock()
	got := slices.Clone(agent.answers)
	agent.mu.Unlock()
	require.ElementsMatch(t, want, got)

	dir.touch(t, "long")
	run.awaitEnd(t, ir.Succeeded)
}
