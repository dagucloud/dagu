// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

// Package opencodetest fakes an OpenCode server, so that tests need no coding agent.
package opencodetest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/require"
)

// Agent is an OpenCode server. Each of its sessions asks one question, and is done
// once it has the answer.
type Agent struct {
	// Executable starts the server for one process, whose password it takes until Kill.
	Executable string

	processes string // The file with the ID and the password of each process.

	mu       sync.Mutex
	sessions int
	asked    map[string]string // The prompt of each session that waits for its answer.
	replied  map[string]string // The prompt of each session that has it.
	lost     map[string]bool
	answers  []string
	streams  map[chan string]bool
}

// New returns a server that runs until the test ends. It needs a POSIX shell.
func New(t *testing.T) *Agent {
	t.Helper()
	dir := t.TempDir()
	agent := &Agent{
		Executable: filepath.Join(dir, "opencode"), processes: filepath.Join(dir, "processes"),
		asked: map[string]string{}, replied: map[string]string{}, lost: map[string]bool{}, streams: map[chan string]bool{},
	}
	server := httptest.NewServer(agent)
	t.Cleanup(server.Close)
	script := fmt.Sprintf("#!/bin/sh\necho \"$$ $OPENCODE_SERVER_PASSWORD\" >> %s\necho 'opencode server listening on %s'\nexec sleep 600\n",
		test.PosixQuote(agent.processes), server.URL)
	require.NoError(t, os.WriteFile(agent.Executable, []byte(script), 0700)) //nolint:gosec // The test runs the script.
	return agent
}

// Kill ends every process of the server. Its sessions stay, as those of OpenCode do.
func (a *Agent) Kill(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile(a.processes)
	require.NoError(t, err)
	require.NoError(t, os.Remove(a.processes))
	for line := range strings.Lines(string(data)) {
		pid, _, _ := strings.Cut(line, " ")
		require.NoError(t, exec.Command("kill", pid).Run()) //nolint:gosec // A process that the script started.
	}
}

// Lose makes the server forget session.
func (a *Agent) Lose(session string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.lost[session] = true
}

// Answers returns each answer that the server got, with its session.
func (a *Agent) Answers() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.answers)
}

func (a *Agent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, password, _ := r.BasicAuth()
	if processes, _ := os.ReadFile(a.processes); password == "" || !strings.Contains(string(processes), " "+password+"\n") {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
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
	case route == "GET session" && a.lost[parts[1]]:
		w.WriteHeader(http.StatusNotFound)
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

func (a *Agent) reply(w http.ResponseWriter, body any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(body)
}

// send gives an event to every open stream. The caller holds the lock.
func (a *Agent) send(kind string, properties any) {
	event, _ := json.Marshal(map[string]any{"type": kind, "properties": properties})
	for stream := range a.streams {
		stream <- string(event)
	}
}

func (a *Agent) stream(w http.ResponseWriter, r *http.Request) {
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
