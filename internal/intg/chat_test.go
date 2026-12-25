// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package intg_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/test"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fake OpenRouter answers only requests that name the azure/eu endpoint
// first, as an account allowing only zero-data-retention endpoints does for a
// model whose one such endpoint carries a regional surcharge.
func TestChatProviderOrder(t *testing.T) {
	t.Parallel()

	for name, with := range map[string]string{
		"shared": `
      provider: openrouter
      model: openai/gpt-6.1-terra
      base_url: %[1]s
      provider_order: [azure/eu]`,
		"fallback entry": `
      model:
        - provider: openrouter
          name: openai/gpt-6.1-terra
          base_url: %[1]s
        - provider: openrouter
          name: openai/gpt-6.1-terra
          base_url: %[1]s
          provider_order: [azure/eu]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Provider struct {
						Order []string `json:"order"`
					} `json:"provider"`
				}
				assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))
				if !slices.Equal(body.Provider.Order, []string{"azure/eu"}) {
					w.WriteHeader(http.StatusNotFound)
					_, _ = fmt.Fprint(w, `{"error":{"message":"No endpoints found matching your data policy"}}`)
					return
				}
				_, _ = fmt.Fprint(w, `{"choices":[{"message":{"role":"assistant","content":"routed"},"finish_reason":"stop"}]}`)
			}))
			defer server.Close()

			th := test.Setup(t)
			dag := th.DAG(t, `
env:
  - OPENROUTER_TEST_KEY: test-key
steps:
  - action: chat.completion
    output: ANSWER
    with:
      api_key_name: OPENROUTER_TEST_KEY
      stream: false
      prompt: Hello.`+fmt.Sprintf(with, server.URL)+`
`)
			dag.Agent().RunSuccess(t)

			dag.AssertLatestStatus(t, ir.Succeeded)
			dag.AssertOutputs(t, map[string]any{"ANSWER": "routed"})
		})
	}
}

// chatModel is a model that replies "re: " and the last message it got.
type chatModel struct {
	mu       sync.Mutex
	requests []string
}

func (m *chatModel) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Messages) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	contents := make([]string, 0, len(body.Messages))
	for _, message := range body.Messages {
		contents = append(contents, message.Content)
	}
	m.mu.Lock()
	m.requests = append(m.requests, strings.Join(contents, "|"))
	m.mu.Unlock()
	_, _ = fmt.Fprintf(w, `{"choices":[{"message":{"role":"assistant","content":"re: %s"},"finish_reason":"stop"}]}`, contents[len(contents)-1])
}

// A chat goes on, and ends, while another branch of the run runs: in the run, in a
// child run that waits, and in a child run beside it, whose turns meet no other. Each
// message reaches the model once, after the messages before it.
func TestChatWhileRunning(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX shell gates")
	}
	model := &chatModel{}
	modelServer := httptest.NewServer(model)
	defer modelServer.Close()
	server := test.SetupServer(t, test.WithCaptureLoggingOutput())
	dir := decisionDir(t.TempDir())
	defer dir.touch(t, "long")
	talk := func(prompt string) string {
		return fmt.Sprintf(`  - id: talk
    action: chat.completion
    with:
      provider: local
      model: test-model
      base_url: %s
      stream: false
      prompt: %s
      chat: true
`, modelServer.URL, prompt)
	}
	run := startLiveRun(t, server, "chat-running", fmt.Sprintf(`type: graph
steps:
  - id: long
    run: while [ ! -f %[1]s/long ]; do sleep 0.05; done
%[2]s  - id: after_talk
    depends: talk
    run: echo after_talk >> %[1]s/runs
  - id: group
    action: dag.run
    with:
      dag: chat-item
    parallel:
      items: [ITEM=a, ITEM=b]
  - id: after_group
    depends: group
    run: echo after_group >> %[1]s/runs
---
name: chat-item
type: graph
params:
  - ITEM: none
steps:
%[3]s  - id: after
    depends: talk
    run: echo "after-${params.ITEM}" >> %[1]s/runs
`, test.PosixQuote(string(dir)), talk("root"), talk(`"${params.ITEM}"`)))
	run.await(t, ir.NodeWaiting, "talk", "group")
	run.await(t, ir.NodeRunning, "long")

	runs := []string{"", run.child(t, 0, "group"), run.child(t, 1, "group")}
	act := func(childRunID, action string, body any, want int) string {
		t.Helper()
		url := run.url()
		if childRunID != "" {
			url += "/sub-dag-runs/" + childRunID
		}
		return run.server.Client().Post(url+"/steps/talk/"+action, body).ExpectStatus(want).Send(t).Body
	}
	for _, message := range []string{"one", "two"} {
		for _, id := range runs {
			require.Contains(t, act(id, "messages", map[string]string{"message": message}, http.StatusOK), `"resumed":true`)
		}
		for _, id := range runs {
			run.awaitIn(t, id, ir.NodeWaiting, "talk")
		}
	}
	for _, id := range runs {
		require.Contains(t, act(id, "end-chat", nil, http.StatusOK), `"resumed":true`)
	}
	run.await(t, ir.NodeSucceeded, "talk", "after_talk", "group", "after_group")
	run.await(t, ir.NodeRunning, "long")
	act("", "messages", map[string]string{"message": "late"}, http.StatusConflict)

	dir.touch(t, "long")
	run.awaitEnd(t, ir.Succeeded)
	dir.requireRan(t, "after_talk", "after-a", "after-b", "after_group")
	model.mu.Lock()
	defer model.mu.Unlock()
	var want []string
	for _, prompt := range []string{"root", "a", "b"} {
		want = append(want, prompt, prompt+"|re: "+prompt+"|one", prompt+"|re: "+prompt+"|one|re: one|two")
	}
	assert.ElementsMatch(t, want, model.requests)
}
