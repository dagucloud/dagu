// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec090_agent_tools_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/dagucloud/dagu/v2/conformance/harness"
	"github.com/stretchr/testify/require"
)

type chatRequest struct {
	Model    string `json:"model"`
	Messages []struct {
		Role       string `json:"role"`
		Content    string `json:"content"`
		ToolCallID string `json:"tool_call_id"`
	} `json:"messages"`
	Tools []struct {
		Function struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			Parameters  struct {
				Properties map[string]struct {
					Description string   `json:"description"`
					Enum        []string `json:"enum"`
				} `json:"properties"`
				Required []string `json:"required"`
			} `json:"parameters"`
		} `json:"function"`
	} `json:"tools"`
}

// toolNames returns the names of the tools as the request lists them.
func (r chatRequest) toolNames() []string {
	names := make([]string, 0, len(r.Tools))
	for _, tool := range r.Tools {
		names = append(names, tool.Function.Name)
	}
	return names
}

// message returns the text of the first message that has the role, or "".
func (r chatRequest) message(role string) string {
	for _, m := range r.Messages {
		if m.Role == role {
			return m.Content
		}
	}
	return ""
}

// lastMessage returns the last message of the request, which is the tool
// result after a tool call.
func (r chatRequest) lastMessage(t *testing.T) (role, content string) {
	t.Helper()
	require.NotEmpty(t, r.Messages)
	last := r.Messages[len(r.Messages)-1]
	return last.Role, last.Content
}

// llm is a local OpenAI-compatible server. Request i gets the tool call
// calls[i] while there is one, and a final answer after that or when
// calls[i] is empty. It records every request, and calls onRequest, when
// set, with the number of each request before it answers.
type llm struct {
	srv       *httptest.Server
	mu        sync.Mutex
	requests  []chatRequest
	onRequest func(count int)
}

func newLLM(t *testing.T, calls ...string) *llm {
	t.Helper()

	l := &llm{}
	l.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req chatRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Errorf("decode request: %v", err)
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		l.mu.Lock()
		l.requests = append(l.requests, req)
		count := len(l.requests)
		onRequest := l.onRequest
		l.mu.Unlock()
		if onRequest != nil {
			onRequest(count)
		}

		w.Header().Set("Content-Type", "application/json")
		if count <= len(calls) && calls[count-1] != "" {
			_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"","tool_calls":[` + calls[count-1] + `]},"finish_reason":"tool_calls"}]}`))
			return
		}
		_, _ = w.Write([]byte(`{"choices":[{"message":{"role":"assistant","content":"done"},"finish_reason":"stop"}]}`))
	}))
	t.Cleanup(l.srv.Close)
	return l
}

func (l *llm) captured() []chatRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.requests)
}

func toolCall(name, arguments string) string {
	quoted, _ := json.Marshal(arguments)
	return `{"id":"call_1","type":"function","function":{"name":"` + name + `","arguments":` + string(quoted) + `}}`
}

func env(l *llm, extra ...string) []string {
	return append([]string{"LLM_BASE_URL=" + l.srv.URL, "CUSTOMER=c-42"}, extra...)
}

// Spec 090, "The key dags": a DAG with no description gets the tool
// description "Run the DAG <name>.".
func TestDAGWithoutDescriptionGetsADefault(t *testing.T) {
	t.Parallel()

	l := newLLM(t)
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env(l), "start", "tools_default_description.yaml")
	result.ExpectExitCode(0)

	requests := l.captured()
	require.Len(t, requests, 1)
	require.Equal(t, []string{"silent"}, requests[0].toolNames())
	require.Equal(t, "Run the DAG silent.", requests[0].Tools[0].Function.Description)
}

// Spec 090, "params": an input that the workflow fixes is absent from the
// schema that the model sees, and Dagu applies it. An input marked from_ai
// keeps the description that the author wrote.
func TestFixedInputIsHiddenAndApplied(t *testing.T) {
	t.Parallel()

	l := newLLM(t, toolCall("refund", `{"AMOUNT":"5"}`))
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env(l), "start", "tools_params.yaml")
	result.ExpectExitCode(0)

	requests := l.captured()
	require.Len(t, requests, 2)
	require.Len(t, requests[0].Tools, 1)
	parameters := requests[0].Tools[0].Function.Parameters
	require.NotContains(t, parameters.Properties, "CUSTOMER_ID")
	require.NotContains(t, parameters.Required, "CUSTOMER_ID")
	require.Contains(t, parameters.Properties, "AMOUNT")
	require.Equal(t, "Amount to refund, in euros", parameters.Properties["AMOUNT"].Description)

	role, content := requests[1].lastMessage(t)
	require.Equal(t, "tool", role)
	require.JSONEq(t, `{"RESULT":"refund 5 to c-42"}`, content)
}

// Spec 090, "params": a model argument that names a fixed input gives an
// error result, as for each input that the schema does not show. The fixed
// value wins: no child run starts with the value of the model, and the step
// goes on.
func TestModelArgumentForAFixedInputIsAnErrorResult(t *testing.T) {
	t.Parallel()

	l := newLLM(t, toolCall("refund", `{"CUSTOMER_ID":"someone-else","AMOUNT":"5"}`))
	dagu := harness.NewRunner(t)
	result := dagu.RunWithEnv(env(l), "start", "tools_params.yaml")
	result.ExpectExitCode(0)

	requests := l.captured()
	require.Len(t, requests, 2)
	role, content := requests[1].lastMessage(t)
	require.Equal(t, "tool", role)
	require.Contains(t, content, `tool "refund" has no input "CUSTOMER_ID"`)
	require.NotContains(t, content, "refund 5 to")
}

// Spec 090, "Errors": dagu validate rejects a tool map on a chat.completion
// step, an item of the list form that is not a DAG name, the list form beside
// dags, and an entry with an unknown key or with no name. The error gives the
// path of the key.
func TestValidateRejectsBadToolEntries(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fixture  string
		messages []string
	}{
		{"invalid_builtin_on_chat.yaml", []string{`llm.tools`, `must be a list of DAG names`}},
		{"invalid_tools_as_list.yaml", []string{`llm.tools[0]`, `must be the name of a DAG`}},
		{"invalid_dags_with_tools_list.yaml", []string{`llm.dags`, `cannot be used together`}},
		{"invalid_tool_entry_unknown_key.yaml", []string{`llm.dags[0]: unknown field "retries".`}},
		{"invalid_tool_entry_name_missing.yaml", []string{`llm.dags[0].name`, `name is required`}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("validate", tc.fixture)
			result.ExpectNonZeroExitCode()
			output := result.Stdout() + result.Stderr()
			for _, message := range tc.messages {
				require.Contains(t, output, message)
			}
		})
	}
}

// Spec 090, "params": an input with from_ai has no other key. dagu validate
// rejects one, with the path of the input and the other key, and never prints
// the value.
func TestValidateRejectsAKeyBesideFromAI(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("validate", "invalid_from_ai_beside_another_key.yaml")
	result.ExpectNonZeroExitCode()
	output := result.Stdout() + result.Stderr()
	require.Contains(t, output, `llm.dags[0].params.AMOUNT`)
	require.Contains(t, output, `cannot have the key "description"`)
	require.NotContains(t, output, "Amount to refund")
}

// Spec 090, "The list form of tools (deprecated)": a list of DAG names stays
// valid. dagu validate accepts it with exit code 0 and prints a warning.
func TestValidateAcceptsTheDeprecatedToolsList(t *testing.T) {
	t.Parallel()

	dagu := harness.NewRunner(t)
	result := dagu.Run("validate", "tools_list_form.yaml")
	result.ExpectExitCode(0)
	require.Contains(t, result.Stdout()+result.Stderr(), "the list form of tools is deprecated. Use dags.")
}

// Spec 090, "Tool names": two entries that give the same tool name are a
// validation error that names both paths. A character outside
// [A-Za-z0-9_-] counts as an underscore. A tool name above 64 characters is
// a validation error.
func TestValidateRejectsBadToolNames(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fixture  string
		messages []string
	}{
		{"invalid_duplicate_tool_name.yaml", []string{
			`llm.dags[1]`, `tool name "lookup" is also the tool name of llm.dags[0]`}},
		{"invalid_duplicate_tool_name_sanitized.yaml", []string{
			`llm.dags[1]`, `tool name "ops_notify" is also the tool name of llm.dags[0]`}},
		{"invalid_tool_name_too_long.yaml", []string{`llm.dags[0]`, `65 characters`, `limit of 64`}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("validate", tc.fixture)
			result.ExpectNonZeroExitCode()
			output := result.Stdout() + result.Stderr()
			for _, message := range tc.messages {
				require.Contains(t, output, message)
			}
		})
	}
}

// Spec 090, Status: dagu validate rejects a reference to a secret in a fixed
// input, by the name of the secret or of the variable that an env secret
// reads, whole or by a JSON path, on chat.completion and on agent.run. The
// child run keeps its params unmasked.
func TestValidateRejectsASecretInAFixedInput(t *testing.T) {
	t.Parallel()

	const refused = "a fixed input of a DAG tool cannot refer to"
	for _, tc := range []struct {
		fixture  string
		messages []string
	}{
		{"invalid_secret_in_fixed_input.yaml", []string{
			`field 'steps[0].llm.dags[0].params.AUTH': step "ask": ` + refused + ` the secret "TOKEN"`,
			`field 'steps[0].llm.dags[0].params.SOURCE': step "ask": ` + refused + ` the variable "SRC_TOKEN", the source of the secret "TOKEN"`,
			`field 'steps[0].llm.dags[0].params.KEY': step "ask": ` + refused + ` the secret "TOKEN"`,
		}},
		{"invalid_secret_in_agent_fixed_input.yaml", []string{
			`field 'steps[0].with.dags[0].params.AUTH': step "review": ` + refused + ` the secret "TOKEN"`,
		}},
	} {
		t.Run(tc.fixture, func(t *testing.T) {
			t.Parallel()

			dagu := harness.NewRunner(t)
			result := dagu.Run("validate", tc.fixture)
			result.ExpectNonZeroExitCode()
			output := result.Stdout() + result.Stderr()
			for _, message := range tc.messages {
				require.Contains(t, output, message)
			}
		})
	}
}
