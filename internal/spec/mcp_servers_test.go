// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

// mcp_servers takes a connection name or an object, keeps an omitted tools
// apart from an empty one, and declares each connection once. One that
// only mcp_servers names serves the gateway alone, outside Connections; one
// that mcp.call names too stays in Connections with both consumers.
func TestMCPServers(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - id: ask
    action: chat.completion
    with:
      provider: openai
      model: gpt-5
      prompt: Hi.
      mcp_servers:
        - docs
        - connection: tracker
          tools: [search_issues, add_comment]
          unattended: [add_comment]
        - connection: wiki
          tools: []
  - id: call
    action: mcp.call
    with: {connection: tracker, tool: search_issues}
`))
	require.NoError(t, err)

	assert.Equal(t, []ir.MCPServer{
		{Connection: "docs"},
		{Connection: "tracker", Tools: []string{"search_issues", "add_comment"}, Unattended: []string{"add_comment"}},
		{Connection: "wiki", Tools: []string{}},
	}, dag.Steps[0].LLM.MCPServers)
	assert.Equal(t, []ir.ConnectionRef{
		{Name: "tracker", Consumers: []string{spec.ConnectionConsumerMCP, spec.ConnectionConsumerMCPServers}},
	}, dag.Connections)
	assert.Equal(t, []ir.ConnectionRef{
		{Name: "docs", Consumers: []string{spec.ConnectionConsumerMCPServers}},
		{Name: "wiki", Consumers: []string{spec.ConnectionConsumerMCPServers}},
	}, dag.MCPConnections)
	assert.Contains(t, spec.ConnectionConsumers(dag), spec.ConnectionConsumerMCPServers)
	assert.Contains(t, spec.SupportedConnectionConsumers(), spec.ConnectionConsumerMCPServers,
		"a worker serves the gateway through the coordinator, so it reports the consumer")

	// The snapshot keeps tools apart, and a reader of an older release
	// finds no gateway-only connection among the declared ones.
	data, err := json.Marshal(dag)
	require.NoError(t, err)
	var snapshot ir.DAG
	require.NoError(t, json.Unmarshal(data, &snapshot))
	assert.Equal(t, dag.Steps[0].LLM.MCPServers, snapshot.Steps[0].LLM.MCPServers)
	var older struct {
		Connections []ir.ConnectionRef `json:"connections"`
	}
	require.NoError(t, json.Unmarshal(data, &older))
	assert.Equal(t, []ir.ConnectionRef{
		{Name: "tracker", Consumers: []string{spec.ConnectionConsumerMCP, spec.ConnectionConsumerMCPServers}},
	}, older.Connections)
}

// An empty mcp_servers offers no tool, keeps its presence in the snapshot,
// and still keeps the DAG off workers.
func TestMCPServersEmpty(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(
		"steps:\n  - action: chat.completion\n    with: {provider: openai, model: gpt-5, prompt: Hi., mcp_servers: []}\n"))
	require.NoError(t, err)
	require.NotNil(t, dag.Steps[0].LLM.MCPServers)
	assert.Empty(t, dag.Steps[0].LLM.MCPServers)
	assert.Empty(t, dag.MCPConnections)
	assert.Contains(t, spec.ConnectionConsumers(dag), spec.ConnectionConsumerMCPServers)

	data, err := json.Marshal(dag)
	require.NoError(t, err)
	var snapshot ir.DAG
	require.NoError(t, json.Unmarshal(data, &snapshot))
	require.NotNil(t, snapshot.Steps[0].LLM.MCPServers)
}

// An inline entry names its server by url, with its headers keyed by
// lower-case name and its references kept as written for the step to
// resolve. It declares no connection, yet keeps the DAG on workers that
// serve the gateway.
func TestMCPServersInline(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - id: ask
    action: chat.completion
    with:
      provider: openai
      model: gpt-5
      prompt: Hi.
      mcp_servers:
        - tracker
        - name: docs
          url: https://docs.example.com/mcp?key=${DOCS_KEY}
          headers: {X-Api-Key: "${DOCS_TOKEN}"}
          tools: [search]
          unattended: [search]
`))
	require.NoError(t, err)

	assert.Equal(t, []ir.MCPServer{
		{Connection: "tracker"},
		{
			Name:       "docs",
			URL:        "https://docs.example.com/mcp?key=${DOCS_KEY}",
			Headers:    map[string]string{"x-api-key": "${DOCS_TOKEN}"},
			Tools:      []string{"search"},
			Unattended: []string{"search"},
		},
	}, dag.Steps[0].LLM.MCPServers)
	assert.Equal(t, "docs__search", dag.Steps[0].LLM.MCPServers[1].ToolName("search"))
	assert.Equal(t, []ir.ConnectionRef{
		{Name: "tracker", Consumers: []string{spec.ConnectionConsumerMCPServers}},
	}, dag.MCPConnections)
	assert.Contains(t, spec.ConnectionConsumers(dag), spec.ConnectionConsumerMCPServers)

	data, err := json.Marshal(dag)
	require.NoError(t, err)
	var snapshot ir.DAG
	require.NoError(t, json.Unmarshal(data, &snapshot))
	assert.Equal(t, dag.Steps[0].LLM.MCPServers, snapshot.Steps[0].LLM.MCPServers)
}

// The url and the header values of an inline entry are fields of their
// step: a step output that they name orders the step after its producer,
// and an agent.run step cannot refer to a secret in them, since it gets
// none.
func TestMCPServersInlineReferences(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - id: prep
    run: printf 'URL=https://docs.example.com/mcp\n' >> "$DAGU_OUTPUT_FILE"
    outputs:
      - name: URL
  - id: ask
    action: chat.completion
    with:
      provider: openai
      model: gpt-5
      prompt: Hi.
      mcp_servers:
        - name: docs
          url: ${steps.prep.outputs.URL}
`))
	require.NoError(t, err)
	require.NotEmpty(t, dag.Steps[1].InferredDepends)
	assert.Equal(t, "prep", dag.Steps[1].InferredDepends[0].Step)

	// A CLI step would hold a secret of an inline entry, so neither agent.run
	// nor harness.run may refer to one, even when the step lists it.
	for name, step := range map[string]string{
		"AgentRun": `action: agent.run
    with:
      provider: claude
      connection: anthropic-main
      model: m`,
		"HarnessRun": `action: harness.run
    secrets: [DOCS_KEY]
    with:
      provider: claude`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := spec.LoadYAML(context.Background(), []byte(`
secrets:
  - name: DOCS_KEY
    provider: env
    key: SRC_DOCS_KEY
steps:
  - id: review
    `+step+`
      prompt: Hi.
      mcp_servers:
        - name: docs
          url: https://docs.example.com/mcp
          headers: {authorization: "Bearer ${DOCS_KEY}"}
`))
			require.ErrorContains(t, err, `step "review": an inline entry of mcp_servers on a CLI step cannot refer to the secret "DOCS_KEY", because the CLI of the step would hold it; add an mcp connection for a server that needs a key`)
		})
	}
}

// A tool name that the YAML reader takes as a number when it is plain
// loads as a string when quoted, as the editor writes it
// (ui/src/features/visual-editor/doc/ops/fields.ts readsAsNumber).
func TestMCPServersNumericNames(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"1_000", "0b10", "0o17", "0777", "0x1f", "1.5", "0X1.0p0"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			load := func(written string) (*ir.DAG, error) {
				return spec.LoadYAML(context.Background(), []byte(
					"steps:\n  - action: chat.completion\n    with:\n      provider: openai\n      model: gpt-5\n      prompt: Hi.\n      mcp_servers:\n        - connection: tracker\n          tools: ["+written+"]\n"))
			}

			dag, err := load(`"` + name + `"`)
			require.NoError(t, err)
			assert.Equal(t, []string{name}, dag.Steps[0].LLM.MCPServers[0].Tools)

			_, err = load(name)
			require.Error(t, err, "a plain %s is not a tool name", name)
		})
	}
}

// dagu validate refuses each malformed entry, naming it and never its url
// or a header value, and mcp_servers outside a chat.completion step.
func TestMCPServersErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		servers string
		// field is the path of the entry or key that the error names.
		field   string
		wantErr string
	}{
		{name: "NotAList", servers: "docs", wantErr: "mcp_servers must be a list of entries"},
		{name: "Preset", servers: "[work/gmail]", field: "mcp_servers[0]", wantErr: `the entry "work/gmail" names a Google preset`},
		{name: "PresetObject", servers: "[{connection: work, server: gmail}]", wantErr: `the entry "work/gmail" names a Google preset`},
		{name: "InlineAndConnection", servers: "[{name: docs, connection: docs, url: \"https://docs.example.com/mcp\"}]", field: "mcp_servers[0]", wantErr: "an entry names a connection or a url, never both"},
		{name: "InlineNoName", servers: "[{url: \"https://docs.example.com/mcp\"}]", field: "mcp_servers[0].name", wantErr: "an inline entry needs a name"},
		{name: "InlineNameDagu", servers: "[{name: dagu, url: \"https://docs.example.com/mcp\"}]", field: "mcp_servers[0].name", wantErr: `the name "dagu" belongs to the tool bridge`},
		{name: "InlineNameReference", servers: `[{name: "${NAME}", url: "https://docs.example.com/mcp"}]`, field: "mcp_servers[0].name", wantErr: "must be a literal name, not a reference"},
		{name: "InlineScheme", servers: "[{name: docs, url: \"ftp://docs.example.com/mcp\"}]", field: "mcp_servers[0].url", wantErr: "expected the scheme http or https"},
		{name: "InlineUserInfo", servers: "[{name: docs, url: \"https://user:key-secret@docs.example.com/mcp\"}]", field: "mcp_servers[0].url", wantErr: "must not have user information"},
		{name: "InlineUnknownKey", servers: "[{name: docs, url: \"https://docs.example.com/mcp\", header: {}}]", wantErr: `unknown field "header". Did you mean "headers"?`},
		{name: "InlineHeaderReserved", servers: "[{name: docs, url: \"https://docs.example.com/mcp\", headers: {Host: key-secret}}]", field: "mcp_servers[0].headers", wantErr: `header "host" is set by Dagu or is hop-by-hop`},
		{name: "InlineHeaderNotString", servers: "[{name: docs, url: \"https://docs.example.com/mcp\", headers: {x-n: 5}}]", field: "mcp_servers[0].headers.x-n", wantErr: "a header value must be a string"},
		{name: "InlineDuplicate", servers: "[{name: docs, url: \"https://docs.example.com/mcp\"}, {name: docs, url: \"https://docs.example.com/mcp\"}]", field: "mcp_servers[1]", wantErr: `two entries name the server "docs"`},
		{name: "InlineNamesConnection", servers: "[docs, {name: docs, url: \"https://docs.example.com/mcp\"}]", field: "mcp_servers[1]", wantErr: `two entries name the server "docs"`},
		{name: "Null", servers: "null", field: "llm.mcp_servers", wantErr: "mcp_servers must be a list of entries, got null"},
		{name: "Reference", servers: `["${CONN}"]`, wantErr: "must be a literal name, not a reference"},
		{name: "BadName", servers: "[Docs]", wantErr: "must be up to 63 lowercase letters"},
		{name: "Duplicate", servers: "[docs, {connection: docs}]", field: "mcp_servers[1]", wantErr: `two entries name the connection "docs"`},
		{name: "UnknownKey", servers: "[{connection: docs, tool: [a]}]", wantErr: `unknown field "tool". Did you mean "tools"?`},
		{name: "NoConnection", servers: "[{tools: [a]}]", field: "mcp_servers[0].connection", wantErr: "connection must be the name of an mcp connection"},
		{name: "ToolsNotList", servers: "[{connection: docs, tools: search}]", field: "mcp_servers[0].tools", wantErr: "tools must be a list of tool names"},
		{name: "ToolReference", servers: `[{connection: docs, unattended: ["${TOOL}"]}]`, field: "mcp_servers[0].unattended[0]", wantErr: "must be a literal tool name"},
		{name: "NotAnEntry", servers: "[1]", wantErr: "an entry of mcp_servers must be a connection name or an object"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(context.Background(), []byte(
				"steps:\n  - action: chat.completion\n    with:\n      provider: openai\n      model: gpt-5\n      prompt: Hi.\n      mcp_servers: "+tt.servers+"\n"))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.Contains(t, err.Error(), tt.field)
			for _, secret := range []string{"https://docs.example.com", "key-secret"} {
				assert.NotContains(t, err.Error(), secret)
			}
		})
	}

	// A legacy chat step's llm block refuses null as the action form does.
	_, err := spec.LoadYAML(context.Background(), []byte(
		"steps:\n  - type: chat\n    llm: {provider: openai, model: gpt-5, mcp_servers: null}\n    messages:\n      - role: user\n        content: Hi.\n"))
	require.ErrorContains(t, err, "llm.mcp_servers")
	require.ErrorContains(t, err, "mcp_servers must be a list of entries, got null")

	for name, yaml := range map[string]string{
		"DAGLevel":  "llm:\n  provider: openai\n  model: gpt-5\n  mcp_servers: [docs]\nsteps:\n  - action: chat.completion\n    with: {prompt: Hi.}\n",
		"OtherStep": "steps:\n  - command: echo hi\n    llm: {provider: openai, model: gpt-5, mcp_servers: [docs]}\n",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(context.Background(), []byte(yaml))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "mcp_servers works only on a chat.completion step")
		})
	}
}

// An agent.run step of claude takes mcp_servers as chat.completion does, and
// declares each connection with the consumer mcp_servers. A worker of this
// build runs it. Its errors name the key of the step.
func TestAgentRunMCPServers(t *testing.T) {
	t.Parallel()

	const head = "steps:\n  - action: agent.run\n    with:\n      provider: claude\n      connection: anthropic-main\n      model: m\n      prompt: Hi.\n      mcp_servers: "
	dag, err := spec.LoadYAML(context.Background(), []byte(head+"[docs, {connection: tracker, tools: [search], unattended: [search]}]\n"))
	require.NoError(t, err)
	assert.Equal(t, []ir.MCPServer{
		{Connection: "docs"},
		{Connection: "tracker", Tools: []string{"search"}, Unattended: []string{"search"}},
	}, dag.Steps[0].AgentRun.MCPServers)
	assert.Equal(t, []ir.ConnectionRef{
		{Name: "docs", Consumers: []string{spec.ConnectionConsumerMCPServers}},
		{Name: "tracker", Consumers: []string{spec.ConnectionConsumerMCPServers}},
	}, dag.MCPConnections)
	assert.Contains(t, spec.ConnectionConsumers(dag), spec.ConnectionConsumerMCPServersClaude)
	assert.Subset(t, spec.SupportedConnectionConsumers(), spec.ConnectionConsumers(dag))

	dag, err = spec.LoadYAML(context.Background(), []byte(head+"[]\n"))
	require.NoError(t, err)
	require.NotNil(t, dag.Steps[0].AgentRun.MCPServers, "an empty list stays apart from no key")

	for servers, wantErr := range map[string]string{
		"null":         "with.mcp_servers': mcp_servers must be a list of entries, got null",
		"[work/gmail]": `with.mcp_servers[0]': the entry "work/gmail" names a Google preset`,
		"[{name: docs, url: \"https://x/mcp\", connection: docs}]": `with.mcp_servers[0]': an entry names a connection or a url, never both`,
	} {
		_, err := spec.LoadYAML(context.Background(), []byte(head+servers+"\n"))
		require.ErrorContains(t, err, wantErr, servers)
	}
}
