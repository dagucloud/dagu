// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/agentcli"
	"github.com/dagucloud/dagu/v2/internal/connection"
	"github.com/dagucloud/dagu/v2/internal/dispatch"
	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
)

func TestCollectConnections(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
steps:
  - id: unread
    action: mcp.call
    with: {connection: work-google, server: gmail, tool: search_threads}
  - id: events
    action: mcp.call
    with: {connection: work-google, server: calendar, tool: list_events}
  - id: again
    action: mcp.call
    with: {connection: work-google, server: gmail, tool: get_thread}
  - id: each
    foreach:
      items: [a, b]
      steps:
        - id: item
          action: mcp.call
          with: {connection: ops-mail, tool: search}
  - id: plain
    action: mcp.call
    with: {url: "https://mcp.example.com/mcp", tool: t}
handler_on:
  failure:
    action: mcp.call
    with: {connection: alerts, server: chat, tool: send}
`))
	require.NoError(t, err)
	assert.Equal(t, []ir.ConnectionRef{
		{Name: "work-google", Consumers: []string{spec.ConnectionConsumerMCP}, Servers: []string{"gmail", "calendar"}},
		{Name: "ops-mail", Consumers: []string{spec.ConnectionConsumerMCP}},
		{Name: "alerts", Consumers: []string{spec.ConnectionConsumerMCP}, Servers: []string{"chat"}},
	}, dag.Connections)
}

// An http.request step declares its connection with the origin of its
// literal URL, which admission checks, once per origin. A URL that holds a
// reference is left to the step.
func TestCollectHTTPRequestConnections(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
params:
  - name: id
    default: "1"
steps:
  - id: list
    action: http.request
    with: {connection: ops-mail, method: GET, url: "https://gmail.googleapis.com/gmail/v1/users/me/messages"}
  - id: labels
    action: http.request
    with: {connection: ops-mail, method: GET, url: "https://Gmail.googleapis.com/gmail/v1/users/me/labels"}
  - id: one
    action: http.request
    with: {connection: ops-mail, method: GET, url: "https://gmail.googleapis.com/gmail/v1/users/me/messages/${params.id}"}
`))
	require.NoError(t, err)
	assert.Equal(t, []ir.ConnectionRef{
		{Name: "ops-mail", Consumers: []string{spec.ConnectionConsumerHTTP}, Origins: []string{"https://gmail.googleapis.com"}},
	}, dag.Connections)
}

func TestConnectionNameValidation(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		with    string
		wantErr string
	}{
		{name: "Param", with: "connection: ${params.conn}", wantErr: "steps.call.with.connection"},
		{name: "Variable", with: "connection: $CONN", wantErr: "must be a literal name, not a reference"},
		{name: "Uppercase", with: "connection: Work-Google", wantErr: "must be up to 63 lowercase letters"},
		{name: "LeadingHyphen", with: `connection: "-ops"`, wantErr: "must be up to 63 lowercase letters"},
		{name: "TooLong", with: "connection: " + strings.Repeat("a", 64), wantErr: "must be up to 63 lowercase letters"},
		// The executor's config schema rejects a value that is not a string.
		{name: "NotAString", with: "connection: {name: x}", wantErr: `/properties/connection: type: map[name:x] has type "object", want "string"`},
		{name: "ServerReference", with: "connection: work-google\n      server: ${SERVER}", wantErr: "steps.call.with.server"},
		{name: "ServerWithoutConnection", with: "url: https://mcp.example.com/mcp\n      server: gmail", wantErr: "with.server requires with.connection"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(context.Background(), []byte(
				"steps:\n  - id: call\n    action: mcp.call\n    with:\n      tool: t\n      "+tt.with+"\n"))
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

// A connection secret declares its connection, once beside the steps that
// name it with both consumers, and its key must be a literal name.
func TestConnectionSecrets(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
secrets:
  - name: GOOGLE_TOKEN
    provider: connection
    key: work-google
  - name: API_TOKEN
    provider: connection
    key: work-api
  - name: OTHER
    provider: env
    key: work-env
steps:
  - id: unread
    action: mcp.call
    with: {connection: work-google, server: gmail, tool: search_threads}
`))
	require.NoError(t, err)
	assert.Equal(t, []ir.ConnectionRef{
		{Name: "work-google", Consumers: []string{spec.ConnectionConsumerMCP, spec.ConnectionConsumerSecret}, Servers: []string{"gmail"}},
		{Name: "work-api", Consumers: []string{spec.ConnectionConsumerSecret}},
	}, dag.Connections)

	_, err = spec.LoadYAML(context.Background(), []byte(`
secrets:
  - name: TOKEN
    provider: connection
    key: ${CONN}
steps:
  - run: "true"
`))
	require.ErrorContains(t, err, "secrets[0].key")
	require.ErrorContains(t, err, "must be a literal name, not a reference")
}

// A connection that only mail accounts name, its own or its base config's,
// is checked when a step uses the account. One that a step also names is
// checked before the run's first step, and lists both consumers.
func TestCollectMailAccountConnections(t *testing.T) {
	t.Parallel()

	base := createTempYAMLFile(t, `
mail_accounts:
  alerts@example.com:
    imap: {host: imap.example.com}
    connection: alerts-mail
`)
	dagPath := createTempYAMLFile(t, `
mail_accounts:
  ops@example.com:
    imap: {host: imap.example.com}
    connection: ops-mail
  sales@example.com:
    imap: {host: imap.example.com}
    connection: work-api
steps:
  - action: http.request
    with: {connection: work-api, method: GET, url: "https://api.example.com/v1"}
`)
	dag, err := spec.Load(context.Background(), dagPath, spec.WithBaseConfig(base))
	require.NoError(t, err)
	assert.Equal(t, []ir.ConnectionRef{
		{Name: "work-api", Consumers: []string{spec.ConnectionConsumerHTTP, spec.ConnectionConsumerMail}, Origins: []string{"https://api.example.com"}},
		{Name: "alerts-mail", Consumers: []string{spec.ConnectionConsumerMail}, CheckAtUse: true},
		{Name: "ops-mail", Consumers: []string{spec.ConnectionConsumerMail}, CheckAtUse: true},
	}, dag.Connections)
	assert.Equal(t, "ops-mail", dag.MailAccounts["ops@example.com"].Connection)
	assert.Equal(t, []string{spec.ConnectionConsumerHTTP, spec.ConnectionConsumerMail}, spec.ConnectionConsumers(dag))

	// A run's DAG snapshot drops mail accounts and keeps the connections.
	snapshot := &ir.DAG{Connections: dag.Connections}
	assert.Equal(t, []string{spec.ConnectionConsumerMail}, spec.ConnectionConsumers(snapshot))
}

// A base config's smtp connection is inherited whole and checked when mail
// is sent through it. A DAG's own smtp replaces it, so credentials never
// mix.
func TestCollectSMTPConnection(t *testing.T) {
	t.Parallel()

	base := createTempYAMLFile(t, `
smtp:
  host: smtp.example.com
  username: ops@example.com
  connection: ops-mail
`)
	dagPath := createTempYAMLFile(t, "steps:\n  - run: \"true\"\n")
	dag, err := spec.Load(context.Background(), dagPath, spec.WithBaseConfig(base))
	require.NoError(t, err)
	assert.Equal(t, &ir.SMTPConfig{Host: "smtp.example.com", Port: "587", Username: "ops@example.com", Connection: "ops-mail"}, dag.SMTP)
	assert.Equal(t, []ir.ConnectionRef{{Name: "ops-mail", Consumers: []string{spec.ConnectionConsumerMail}, CheckAtUse: true}}, dag.Connections)
	assert.Equal(t, []string{spec.ConnectionConsumerMail}, spec.ConnectionConsumers(dag))

	dagPath = createTempYAMLFile(t, "smtp:\n  username: me\n  password: p\nsteps:\n  - run: \"true\"\n")
	dag, err = spec.Load(context.Background(), dagPath, spec.WithBaseConfig(base))
	require.NoError(t, err)
	assert.Equal(t, &ir.SMTPConfig{Username: "me", Password: "p"}, dag.SMTP)
	assert.Empty(t, dag.Connections)
}

func TestSMTPConnectionErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		smtp    string
		wantErr string
	}{
		{name: "Password", smtp: "{host: h, username: u, password: p, connection: ops-mail}", wantErr: "smtp connection cannot be combined with password or oauth"},
		{name: "OAuth", smtp: "{host: h, username: u, connection: ops-mail, oauth: {provider: google_refresh, client_id: c, client_secret: s, refresh_token: r}}", wantErr: "smtp connection cannot be combined with password or oauth"},
		{name: "NoHost", smtp: "{username: u, connection: ops-mail}", wantErr: "smtp host is required with connection"},
		{name: "NoUsername", smtp: "{host: h, connection: ops-mail}", wantErr: "smtp username is required with connection"},
		{name: "Reference", smtp: "{host: h, username: u, connection: '${CONN}'}", wantErr: `smtp connection "${CONN}" must be a literal name, not a reference`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(context.Background(), []byte("smtp: "+tt.smtp+"\nsteps:\n  - run: \"true\"\n"))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// A DAG uses each connection consumer once, also in a foreach body, a
// handler, or a local DAG. An mcp.call without a connection uses none. The
// snapshot of a run, from which a queued run is dispatched, uses the same
// consumers as the DAG that the YAML loads to.
func TestConnectionConsumers(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		yaml string
		want []string
	}{
		{name: "None", yaml: `
steps:
  - action: mcp.call
    with: {url: "https://mcp.example.com/mcp", tool: t}
`},
		{name: "MCPInForeach", yaml: `
steps:
  - id: each
    foreach:
      items: [a, b]
      steps:
        - action: mcp.call
          with: {connection: work, tool: t}
`, want: []string{spec.ConnectionConsumerMCP}},
		{name: "HTTPInHandlerAndSecret", yaml: `
secrets:
  - name: TOKEN
    provider: connection
    key: work
steps:
  - run: "true"
handler_on:
  failure:
    action: http.request
    with: {connection: work, method: GET, url: "https://api.example.com/v1"}
`, want: []string{spec.ConnectionConsumerHTTP, spec.ConnectionConsumerSecret}},
		{name: "LocalDAG", yaml: `
steps:
  - action: dag.run
    with: {dag: child}
---
name: child
steps:
  - action: mcp.call
    with: {connection: work, tool: t}
  - action: http.request
    with: {connection: work, method: GET, url: "https://api.example.com/v1"}
`, want: []string{spec.ConnectionConsumerHTTP, spec.ConnectionConsumerMCP}},
		{name: "ChatInLocalDAG", yaml: `
steps:
  - action: dag.run
    with: {dag: child}
---
name: child
steps:
  - action: chat.completion
    with: {connection: anthropic-main, model: claude-sonnet-4-6, prompt: Hi.}
`, want: []string{spec.ConnectionConsumerModel}},
		// A DAG with a fallback to claude on a model connection goes only to
		// a worker that runs the claude adapter.
		{name: "ClaudeFallback", yaml: `
steps:
  - action: harness.run
    with:
      provider: copilot
      prompt: Review.
      fallback: [{provider: claude, connection: anthropic-main, model: claude-sonnet-4-6}]
`, want: []string{spec.ConnectionConsumerModel, "model.claude"}},
		// A DAG with codex on a model connection goes only to a worker that
		// runs the codex adapter.
		{name: "CodexAndClaude", yaml: `
steps:
  - action: harness.run
    with:
      provider: codex
      connection: openai-team
      model: gpt-5
      prompt: Review.
      fallback: [{provider: claude, connection: anthropic-main, model: claude-sonnet-4-6}]
`, want: []string{spec.ConnectionConsumerModel, "model.claude", "model.codex"}},
		// A DAG with an agent.run step, also in a local DAG, goes only to a
		// worker that runs agent.run (Spec 091).
		{name: "AgentRunInLocalDAG", yaml: `
steps:
  - action: dag.run
    with: {dag: child}
---
name: child
steps:
  - action: agent.run
    with: {provider: claude, connection: anthropic-main, model: claude-sonnet-4-6, prompt: Review.}
`, want: []string{spec.ConnectionConsumerAgentRun, "agent.run.claude", spec.ConnectionConsumerModel, "model.claude"}},
		// A DAG with mcp_servers on a chat.completion step goes only to a
		// worker that serves the MCP gateway (Spec 095 "On a Worker").
		{name: "MCPServersOnChat", yaml: `
steps:
  - action: chat.completion
    with: {provider: openai, model: gpt-5, prompt: Hi., mcp_servers: [docs]}
`, want: []string{spec.ConnectionConsumerMCPServers}},
		// A DAG with mcp_servers on a CLI step, also in a local DAG, goes only
		// to a worker that also runs the MCP adapter of each CLI of its
		// attempts, fallback entries included.
		{name: "MCPServersOnClaude", yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review.
      mcp_servers: [docs]
  - action: dag.run
    with: {dag: child}
---
name: child
steps:
  - action: agent.run
    with: {provider: claude, connection: anthropic-main, model: claude-sonnet-4-6, prompt: Review., mcp_servers: [docs]}
`, want: []string{
			spec.ConnectionConsumerAgentRun, "agent.run.claude", spec.ConnectionConsumerMCPServers, "mcp_servers.claude",
			spec.ConnectionConsumerModel, "model.claude",
		}},
		{name: "MCPServersOnClaudeFallback", yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review.
      mcp_servers: [docs]
      fallback: [{provider: claude, model: opus}]
`, want: []string{spec.ConnectionConsumerMCPServers, "mcp_servers.claude"}},
		{name: "AgentRunOnCustomHarness", yaml: `
harnesses:
  my-cli: {binary: my-agent}
steps:
  - action: agent.run
    with: {provider: my-cli, prompt: Review.}
`, want: []string{spec.ConnectionConsumerAgentRun, "agent.run.harness"}},
		{name: "AgentRunOnACPAgent", yaml: `
harnesses:
  my-agent: {protocol: acp, binary: my-agent-acp}
steps:
  - action: agent.run
    with: {provider: my-agent, prompt: Review.}
`, want: []string{spec.ConnectionConsumerAgentRun, "agent.run.harness"}},
		{name: "AgentRunFallbackInLocalDAG", yaml: `
steps:
  - action: dag.run
    with: {dag: child}
---
name: child
harnesses:
  my-cli: {binary: my-agent}
  my-agent: {protocol: acp, binary: my-agent-acp}
steps:
  - action: agent.run
    with:
      provider: amp
      prompt: Review.
      fallback: [{provider: my-cli}, {provider: my-agent}]
`, want: []string{spec.ConnectionConsumerAgentRun, "agent.run.amp", "agent.run.harness"}},
		// An entry of harnesses comes before the CLI of its name, has no
		// model adapter, and passes its connection to its command.
		{name: "HarnessNamedLikeCLI", yaml: `
harnesses:
  claude: {binary: my-agent}
llm: {connection: anthropic-main, model: claude-sonnet-4-6}
steps:
  - action: agent.run
    with: {provider: claude, prompt: Review.}
  - action: harness.run
    with: {provider: claude, prompt: Review., fallback: [{provider: claude, connection: work}]}
`, want: []string{spec.ConnectionConsumerAgentRun, "agent.run.harness"}},
		// The connection of an account and of smtp can also serve a step or a
		// secret.
		{name: "MailOnConnectionOfStep", yaml: `
mail_accounts:
  ops@example.com:
    imap: {host: imap.example.com}
    connection: work
steps:
  - action: http.request
    with: {connection: work, method: GET, url: "https://api.example.com/v1"}
`, want: []string{spec.ConnectionConsumerHTTP, spec.ConnectionConsumerMail}},
		{name: "SMTPOnConnectionOfSecret", yaml: `
smtp: {host: smtp.example.com, username: ops@example.com, connection: work}
secrets:
  - {name: TOKEN, provider: connection, key: work}
steps:
  - run: "true"
`, want: []string{spec.ConnectionConsumerMail, spec.ConnectionConsumerSecret}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.NoError(t, err)
			assert.Equal(t, tt.want, spec.ConnectionConsumers(dag))

			data, err := json.Marshal(dag)
			require.NoError(t, err)
			var snapshot ir.DAG
			require.NoError(t, json.Unmarshal(data, &snapshot))
			assert.Equal(t, tt.want, spec.ConnectionConsumers(&snapshot), "snapshot")
		})
	}
}

// A provider that is a reference names its CLI only when the step starts,
// so a step with mcp_servers goes only to a worker that runs the MCP
// adapter of each CLI whose harness.run attempts reach the gateway: a
// worker of this build takes it, and one that lacks one of those adapters
// does not (Spec 095 "On a Worker").
func TestMCPServersOnProviderReference(t *testing.T) {
	t.Parallel()
	dag, err := spec.LoadYAML(context.Background(), []byte(`
params:
  - PROVIDER: claude
steps:
  - action: harness.run
    with:
      provider: "${PROVIDER}"
      prompt: Review.
      mcp_servers: [docs]
`))
	require.NoError(t, err)
	need := spec.ConnectionConsumers(dag)
	worker := spec.SupportedConnectionConsumers()
	require.True(t, dispatch.RunsConnectionConsumers(worker, need))
	adapters := 0
	for _, cli := range agentcli.All() {
		if _, err := (agentcli.Provider{Name: cli.Name, CLI: cli}).HarnessMCP(); err != nil {
			continue
		}
		adapters++
		adapter := spec.ConnectionConsumerMCPServers + "." + cli.Name
		lacking := slices.DeleteFunc(slices.Clone(worker), func(consumer string) bool { return consumer == adapter })
		assert.False(t, dispatch.RunsConnectionConsumers(lacking, need), cli.Name)
	}
	require.NotZero(t, adapters, "no CLI reaches the gateway in harness.run")
}

// Each form of Spec 093 "Keys" by which a chat.completion step uses a model
// connection declares it with the consumer chat.completion, and gives the
// step the connection and model it uses.
func TestChatConnections(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		yaml string
		want *ir.LLMConfig
	}{
		{name: "Step", yaml: `
steps:
  - action: chat.completion
    with: {connection: anthropic-main, model: claude-sonnet-4-6, prompt: Hi.}
`, want: &ir.LLMConfig{Connection: "anthropic-main", Model: "claude-sonnet-4-6"}},
		{name: "ModelEntry", yaml: `
steps:
  - action: chat.completion
    with:
      prompt: Hi.
      model:
        - {provider: openai, name: gpt-4o}
        - {connection: anthropic-main, name: claude-sonnet-4-6}
`, want: &ir.LLMConfig{Models: []ir.ModelEntry{
			{Provider: "openai", Name: "gpt-4o"},
			{Connection: "anthropic-main", Name: "claude-sonnet-4-6"},
		}}},
		{name: "DAGDefault", yaml: `
llm: {connection: anthropic-main, model: claude-sonnet-4-6}
steps:
  - action: chat.completion
    with: {prompt: Hi.}
`, want: &ir.LLMConfig{Connection: "anthropic-main", Model: "claude-sonnet-4-6"}},
		{name: "DAGConnectionStepModel", yaml: `
llm: {connection: anthropic-main, model: claude-sonnet-4-6}
steps:
  - action: chat.completion
    with: {model: claude-opus-4-6, temperature: 0.2, prompt: Hi.}
`, want: &ir.LLMConfig{Connection: "anthropic-main", Model: "claude-opus-4-6"}},
		{name: "DAGModel", yaml: `
llm: {connection: anthropic-main, model: claude-sonnet-4-6}
steps:
  - action: chat.completion
    with: {connection: anthropic-main, temperature: 0.2, prompt: Hi.}
`, want: &ir.LLMConfig{Connection: "anthropic-main", Model: "claude-sonnet-4-6"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.NoError(t, err)
			assert.Equal(t, []ir.ConnectionRef{
				{Name: "anthropic-main", Consumers: []string{connection.ChatCompletion.Name}},
			}, dag.Connections)
			got := dag.Steps[0].LLM
			assert.Equal(t, tt.want.Connection, got.Connection)
			assert.Equal(t, tt.want.Model, got.Model)
			assert.Equal(t, tt.want.Models, got.Models)
		})
	}
}

// A step name names the connection when each step of that name, in the
// steps, the foreach bodies, and the handlers, uses it, and the consumers
// are those of the steps' uses: chat.completion, or the CLI of each
// harness.run attempt, own or of a fallback entry (Spec 094 "Identity
// Checks"). The
// coordinator reads the DAG of the run's snapshot, which keeps no harness
// definitions, so a custom harness named like a CLI with an adapter, which
// passes connection as a flag, does not use the connection there either.
func TestModelConnectionStep(t *testing.T) {
	t.Parallel()

	loaded, err := spec.LoadYAML(context.Background(), []byte(`
llm: {connection: anthropic-main, model: claude-sonnet-4-6}
harnesses:
  codex: {binary: my-agent}
steps:
  - id: ask
    action: chat.completion
    with: {connection: anthropic-main, model: claude-sonnet-4-6, prompt: Hi.}
  - id: loop
    foreach:
      items: [a, b]
      steps:
        - id: inner
          action: chat.completion
          with:
            prompt: Hi.
            model:
              - {provider: openai, name: gpt-4o}
              - {connection: anthropic-main, name: claude-sonnet-4-6}
  - id: review
    action: harness.run
    with:
      provider: claude
      connection: anthropic-main
      model: claude-sonnet-4-6
      prompt: Review.
      fallback: [{provider: pi, connection: openai-team, model: gpt-5}]
  - id: signed_in
    action: harness.run
    with: {provider: claude, prompt: Review.}
  - id: custom
    action: harness.run
    with: {provider: codex, connection: anthropic-main, prompt: Review.}
handler_on:
  exit:
    action: chat.completion
    with: {provider: openai, model: gpt-4o, prompt: Bye.}
`))
	require.NoError(t, err)
	data, err := json.Marshal(loaded)
	require.NoError(t, err)
	var dag *ir.DAG
	require.NoError(t, json.Unmarshal(data, &dag))
	for _, tt := range []struct {
		step, conn string
		found      bool
		consumers  []string
	}{
		{step: "ask", conn: "anthropic-main", found: true, consumers: []string{connection.ChatCompletion.Name}},
		{step: "inner", conn: "anthropic-main", found: true, consumers: []string{connection.ChatCompletion.Name}},
		{step: "ask", conn: "openai-team", found: true},
		{step: "onExit", conn: "anthropic-main", found: true},
		{step: "missing", conn: "anthropic-main"},
		{step: "review", conn: "anthropic-main", found: true, consumers: []string{"claude"}},
		{step: "review", conn: "openai-team", found: true, consumers: []string{"pi"}},
		// A step with no connection of its own can take llm.connection, as
		// a run does under ai.require_connections.
		{step: "signed_in", conn: "anthropic-main", found: true, consumers: []string{"claude"}},
		{step: "custom", conn: "anthropic-main", found: true},
	} {
		found, steps := spec.ModelConnectionStep(dag, tt.step, tt.conn)
		assert.Equal(t, tt.found, found, tt.step)
		var want [][]string
		if tt.consumers != nil {
			want = [][]string{tt.consumers}
		}
		assert.Equal(t, want, steps, tt.step+" "+tt.conn)
	}
}

// A chat step that inherits llm.connection gets a copy of the DAG's llm
// block without its provider, base_url, and api_key_name, so no reader of
// the step can use them in place of the connection. The DAG's block keeps
// them for the steps and the agent loop that use a provider.
func TestChatConnectionInheritedCopy(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
llm:
  connection: anthropic-main
  provider: local
  base_url: http://127.0.0.1:11434/v1
  api_key_name: LOCAL_KEY
  model: claude-sonnet-4-6
steps:
  - action: chat.completion
    with: {prompt: Hi.}
`))
	require.NoError(t, err)
	got := dag.Steps[0].LLM
	assert.Equal(t, "anthropic-main", got.Connection)
	assert.Equal(t, "claude-sonnet-4-6", got.Model)
	assert.Empty(t, got.Provider)
	assert.Empty(t, got.BaseURL)
	assert.Empty(t, got.APIKeyName)
	assert.Equal(t, "local", dag.LLM.Provider)
}

// A base config's llm and a DAG's llm never mix a connection of one with a
// model or provider of the other: a DAG block that sets a provider or a
// model list replaces an inherited connection and its model, and one that
// sets a connection replaces an inherited provider, its keys, and model. A
// DAG block that sets only a model keeps the inherited connection.
func TestChatConnectionBaseConfig(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		base    string
		llm     string
		want    *ir.LLMConfig
		wantErr string
	}{
		{
			name: "ProviderReplacesConnection",
			base: "llm: {connection: anthropic-main, model: claude-sonnet-4-6}",
			llm:  "{provider: openai, model: gpt-4o}",
			want: &ir.LLMConfig{Provider: "openai", Model: "gpt-4o"},
		},
		{
			name: "ListReplacesConnection",
			base: "llm: {connection: anthropic-main, model: claude-sonnet-4-6}",
			llm:  "{model: [{provider: openai, name: gpt-4o}]}",
			want: &ir.LLMConfig{Models: []ir.ModelEntry{{Provider: "openai", Name: "gpt-4o"}}},
		},
		{
			name: "ConnectionReplacesProvider",
			base: "llm: {provider: openai, model: gpt-4o, api_key_name: OPENAI_KEY}",
			llm:  "{connection: anthropic-main, model: claude-sonnet-4-6}",
			want: &ir.LLMConfig{Connection: "anthropic-main", Model: "claude-sonnet-4-6"},
		},
		{
			name:    "ConnectionTakesNoInheritedModel",
			base:    "llm: {provider: openai, model: gpt-4o}",
			llm:     "{connection: anthropic-main}",
			wantErr: `connection "anthropic-main" needs a model`,
		},
		{
			name: "ModelKeepsConnection",
			base: "llm: {connection: anthropic-main, model: claude-sonnet-4-6}",
			llm:  "{model: claude-opus-4-6}",
			want: &ir.LLMConfig{Connection: "anthropic-main", Model: "claude-opus-4-6"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(
				"llm: "+tt.llm+"\nsteps:\n  - action: chat.completion\n    with: {prompt: Hi.}\n"),
				spec.WithBaseConfigContent([]byte(tt.base+"\n")))
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			got := dag.Steps[0].LLM
			assert.Equal(t, tt.want.Connection, got.Connection)
			assert.Equal(t, tt.want.Provider, got.Provider)
			assert.Equal(t, tt.want.Model, got.Model)
			assert.Equal(t, tt.want.Models, got.Models)
			assert.Equal(t, tt.want.Provider, dag.LLM.Provider)
			assert.Empty(t, dag.LLM.APIKeyName)
		})
	}
}

// A chat step's own provider or model list wins over llm.connection of the
// DAG (Spec 093 "Keys", rules 1 and 3), and a DAG whose llm.connection no
// chat step uses declares no connection.
func TestChatConnectionUnused(t *testing.T) {
	t.Parallel()

	for name, with := range map[string]string{
		"Provider":  "{provider: openai, model: gpt-4o, prompt: Hi.}",
		"ModelList": "{model: [{provider: openai, name: gpt-4o}], prompt: Hi.}",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(`
llm: {connection: anthropic-main, model: claude-sonnet-4-6}
steps:
  - action: chat.completion
    with: `+with+`
`))
			require.NoError(t, err)
			assert.Empty(t, dag.Connections)
			assert.Empty(t, dag.Steps[0].LLM.Connection)
		})
	}
}

func TestChatConnectionErrors(t *testing.T) {
	t.Parallel()

	const conflict = `a model on connection "anthropic-main" takes no provider, base_url, or api_key_name`
	const noModel = `connection "anthropic-main" needs a model`
	const besideList = `connection "anthropic-main" cannot be combined with a model list`
	const dagList = "llm:\n  connection: anthropic-main\n  model: [{provider: anthropic, name: claude-sonnet-4-6}]\n"
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{name: "Reference", yaml: `
steps:
  - action: chat.completion
    with: {connection: "${CONN}", model: m, prompt: Hi.}
`, wantErr: "must be a literal name, not a reference"},
		{name: "Provider", yaml: `
steps:
  - action: chat.completion
    with: {connection: anthropic-main, provider: anthropic, model: m, prompt: Hi.}
`, wantErr: conflict},
		{name: "BaseURL", yaml: `
steps:
  - action: chat.completion
    with: {connection: anthropic-main, base_url: "https://api.example.com", model: m, prompt: Hi.}
`, wantErr: conflict},
		{name: "APIKeyName", yaml: `
steps:
  - action: chat.completion
    with: {connection: anthropic-main, api_key_name: KEY, model: m, prompt: Hi.}
`, wantErr: conflict},
		{name: "DAGConnectionStepBaseURL", yaml: `
llm: {connection: anthropic-main, model: m}
steps:
  - action: chat.completion
    with: {base_url: "https://api.example.com", prompt: Hi.}
`, wantErr: conflict},
		{name: "EntryProvider", yaml: `
steps:
  - action: chat.completion
    with:
      prompt: Hi.
      model: [{connection: anthropic-main, provider: anthropic, name: m}]
`, wantErr: conflict},
		{name: "EntryReference", yaml: `
steps:
  - action: chat.completion
    with:
      prompt: Hi.
      model: [{connection: "${CONN}", name: m}]
`, wantErr: "llm.model[0].connection"},
		{name: "ModelList", yaml: `
steps:
  - action: chat.completion
    with:
      connection: anthropic-main
      prompt: Hi.
      model: [{connection: anthropic-main, name: m}]
`, wantErr: besideList},
		{name: "InheritedList", yaml: dagList + `
steps:
  - action: chat.completion
    with: {prompt: Hi.}
`, wantErr: besideList},
		{name: "InheritedListOwnKey", yaml: dagList + `
steps:
  - action: chat.completion
    with: {temperature: 0.2, prompt: Hi.}
`, wantErr: besideList},
		{name: "OwnConnectionInheritedList", yaml: dagList + `
steps:
  - action: chat.completion
    with: {connection: anthropic-main, prompt: Hi.}
`, wantErr: besideList},
		{name: "NoModel", yaml: `
steps:
  - action: chat.completion
    with: {connection: anthropic-main, prompt: Hi.}
`, wantErr: noModel},
		{name: "OtherDAGConnection", yaml: `
llm: {connection: openai-team, model: gpt-4o}
steps:
  - action: chat.completion
    with: {connection: anthropic-main, prompt: Hi.}
`, wantErr: noModel},
		{name: "DAGConnectionNoModel", yaml: `
llm: {connection: anthropic-main}
steps:
  - action: chat.completion
    with: {prompt: Hi.}
`, wantErr: noModel},
		{name: "DAGReference", yaml: `
llm: {connection: "${CONN}", model: m}
steps:
  - action: chat.completion
    with: {prompt: Hi.}
`, wantErr: "llm.connection"},
		{name: "OtherAction", yaml: `
steps:
  - action: browser.run
    with:
      llm: {connection: anthropic-main, model: m}
      url: https://portal.example.com
      do:
        - act: Sign in
`, wantErr: "connection works only on a chat.completion step"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// Each form of Spec 093 "Keys" by which a harness.run attempt uses a model
// connection declares it with the attempt's CLI as the consumer, and gives
// the attempt the connection and model it uses.
func TestHarnessConnections(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		yaml string
		want agentcli.ModelConnection
	}{
		{name: "Step", yaml: `
steps:
  - action: harness.run
    with: {provider: codex, connection: openai-team, model: "${MODEL}", effort: high, prompt: Review.}
`, want: agentcli.ModelConnection{Provider: "codex", Name: "openai-team", Model: "${MODEL}"}},
		{name: "Fallback", yaml: `
steps:
  - action: harness.run
    with:
      provider: copilot
      prompt: Review.
      fallback: [{provider: pi, connection: openai-team, model: gpt-5, api-key: false}]
`, want: agentcli.ModelConnection{Attempt: 1, Provider: "pi", Name: "openai-team", Model: "gpt-5"}},
		{name: "DAGModel", yaml: `
llm: {connection: openai-team, model: gpt-5}
steps:
  - action: harness.run
    with: {provider: claude, connection: openai-team, prompt: Review.}
`, want: agentcli.ModelConnection{Provider: "claude", Name: "openai-team", Model: "gpt-5"}},
		{name: "HarnessDefaults", yaml: `
harness: {provider: opencode, connection: openai-team, model: gpt-5, managed: false}
steps:
  - action: harness.run
    with: {prompt: Review.}
`, want: agentcli.ModelConnection{Provider: "opencode", Name: "openai-team", Model: "gpt-5"}},
		// The key provider selects goose, whose option --provider conflicts
		// with a connection.
		{name: "Goose", yaml: `
steps:
  - action: harness.run
    with: {provider: goose, connection: openai-team, model: gpt-5, prompt: Review.}
`, want: agentcli.ModelConnection{Provider: "goose", Name: "openai-team", Model: "gpt-5"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.NoError(t, err)
			assert.Equal(t, []ir.ConnectionRef{
				{Name: "openai-team", Consumers: []string{tt.want.Provider}},
			}, dag.Connections)
			consumers := []string{spec.ConnectionConsumerModel, "model." + tt.want.Provider}
			assert.Equal(t, consumers, spec.ConnectionConsumers(dag))
			assert.Equal(t, []agentcli.ModelConnection{tt.want},
				agentcli.ModelConnections(dag.Steps[0], dag.Harnesses, dag.LLM, true))
		})
	}
}

// A CLI with no adapter never takes llm.connection, and a custom harness
// passes connection to its CLI as a flag (Spec 093 "Keys", "Policy").
func TestHarnessConnectionUnused(t *testing.T) {
	t.Parallel()

	for name, yaml := range map[string]string{
		"NoAdapter": `
llm: {connection: openai-team, model: gpt-5}
steps:
  - action: harness.run
    with: {provider: amp, prompt: Review.}
`,
		"CustomHarness": `
harnesses:
  my-cli: {binary: my-agent}
steps:
  - action: harness.run
    with: {provider: my-cli, connection: "${PROFILE}", prompt: Review.}
`,
		"CustomHarnessNamedLikeBuiltin": `
harnesses:
  claude: {binary: my-agent}
steps:
  - action: harness.run
    with: {provider: claude, connection: "${PROFILE}", effort: extreme, settings: ./s.json, prompt: Review.}
`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(context.Background(), []byte(yaml))
			require.NoError(t, err)
			assert.Empty(t, dag.Connections)
			assert.Empty(t, spec.ConnectionConsumers(dag))
		})
	}
}

func TestHarnessConnectionErrors(t *testing.T) {
	t.Parallel()

	const noModel = `connection "openai-team" needs a model`
	const conflict = "option_conflict: option"
	tests := []struct {
		name    string
		yaml    string
		wantErr string
	}{
		{name: "Reference", yaml: `
steps:
  - action: harness.run
    with: {provider: claude, connection: "${CONN}", model: m, prompt: Review.}
`, wantErr: "must be a literal name, not a reference"},
		{name: "NotString", yaml: `
steps:
  - action: harness.run
    with: {provider: claude, connection: [openai-team], model: m, prompt: Review.}
`, wantErr: "connection must be a literal name"},
		{name: "AdapterMissing", yaml: `
steps:
  - action: harness.run
    with: {provider: cursor, connection: openai-team, model: m, prompt: Review.}
`, wantErr: `adapter_missing: the provider "cursor" has no adapter`},
		{name: "ProviderReference", yaml: `
steps:
  - action: harness.run
    with: {provider: "${CLI}", connection: openai-team, model: m, prompt: Review.}
`, wantErr: "a step whose provider is a reference cannot have connection"},
		{name: "NoModel", yaml: `
steps:
  - action: harness.run
    with: {provider: claude, connection: openai-team, prompt: Review.}
`, wantErr: noModel},
		{name: "ModelNotString", yaml: `
llm: {connection: openai-team, model: gpt-5}
steps:
  - action: harness.run
    with: {provider: codex, connection: openai-team, model: [oops], prompt: Review.}
`, wantErr: "with.model': model must be a non-empty string beside connection"},
		{name: "OtherDAGConnection", yaml: `
llm: {connection: anthropic-main, model: claude-sonnet-4-6}
steps:
  - action: harness.run
    with: {provider: codex, connection: openai-team, prompt: Review.}
`, wantErr: noModel},
		{name: "Effort", yaml: `
steps:
  - action: harness.run
    with: {provider: claude, connection: openai-team, model: m, effort: extreme, prompt: Review.}
`, wantErr: "effort must be one of low, medium, high, xhigh, max"},
		{name: "EffortUnsupported", yaml: `
steps:
  - action: harness.run
    with: {provider: droid, connection: openai-team, model: m, effort: max, prompt: Review.}
`, wantErr: `effort_unsupported: the provider "droid" accepts the effort levels low, medium, high, xhigh`},
		{name: "NoEffortLevel", yaml: `
steps:
  - action: harness.run
    with: {provider: goose, connection: openai-team, model: m, effort: low, prompt: Review.}
`, wantErr: `effort_unsupported: the provider "goose" accepts no effort level`},
		{name: "ClaudeSettings", yaml: `
steps:
  - action: harness.run
    with: {provider: claude, connection: openai-team, model: m, settings: ./s.json, prompt: Review.}
`, wantErr: conflict + ` "settings"`},
		{name: "ClaudeSettingSources", yaml: `
steps:
  - action: harness.run
    with: {provider: claude, connection: openai-team, model: m, setting_sources: "user,project", prompt: Review.}
`, wantErr: conflict + ` "setting_sources"`},
		// The flag of the key carries the value after "=", so the key still
		// names the option.
		{name: "ClaudeSettingsAssignment", yaml: `
steps:
  - action: harness.run
    with: {provider: claude, connection: openai-team, model: m, "settings=./s.json": true, prompt: Review.}
`, wantErr: conflict + ` "settings=./s.json"`},
		{name: "CodexLocalProvider", yaml: `
steps:
  - action: harness.run
    with: {provider: codex, connection: openai-team, model: m, local_provider: ollama, prompt: Review.}
`, wantErr: conflict},
		// An app server of codex has a provider and a credential of its own.
		{name: "CodexRemote", yaml: `
steps:
  - action: harness.run
    with: {provider: codex, connection: openai-team, model: m, remote: "ws://host:4500", prompt: Review.}
`, wantErr: conflict + ` "remote"`},
		{name: "CodexRemoteAuthTokenEnv", yaml: `
steps:
  - action: harness.run
    with: {provider: codex, connection: openai-team, model: m, remote_auth_token_env: TOKEN, prompt: Review.}
`, wantErr: conflict + ` "remote_auth_token_env"`},
		// Codex Cloud runs the task with its own sign-in, never the relay.
		{name: "CodexCloud", yaml: `
steps:
  - action: harness.run
    with: {provider: codex, connection: openai-team, model: m, cloud: true, prompt: Review.}
`, wantErr: conflict + ` "cloud"`},
		{name: "OpenCodeManaged", yaml: `
steps:
  - action: harness.run
    with: {provider: opencode, connection: openai-team, model: m, managed: true, prompt: Review.}
`, wantErr: conflict + ` "managed"`},
		// A recipe of goose names a provider of its own.
		{name: "GooseRecipe", yaml: `
steps:
  - action: harness.run
    with: {provider: goose, connection: openai-team, model: m, recipe: ./r.yaml, prompt: Review.}
`, wantErr: conflict + ` "recipe"`},
		// Only the exact key provider selects the CLI; this key passes the
		// option --provider of goose.
		{name: "GooseProviderOption", yaml: `
steps:
  - action: harness.run
    with: {provider: goose, connection: openai-team, model: m, "provider=openai": true, prompt: Review.}
`, wantErr: conflict + ` "provider=openai"`},
		// Project-local files of pi can register another provider.
		{name: "PiApprove", yaml: `
steps:
  - action: harness.run
    with: {provider: pi, connection: openai-team, model: m, approve: true, prompt: Review.}
`, wantErr: conflict + ` "approve"`},
		// An extension can register a provider of its own name dagu.
		{name: "PiExtension", yaml: `
steps:
  - action: harness.run
    with: {provider: pi, connection: openai-team, model: m, extension: ./override.ts, prompt: Review.}
`, wantErr: conflict + ` "extension"`},
		{name: "FallbackServer", yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review.
      fallback: [{provider: opencode, connection: openai-team, model: m, server: "http://127.0.0.1:4096"}]
`, wantErr: "with.fallback[0].server"},
		{name: "ArgsOption", yaml: `
steps:
  - action: harness.run
    with: {provider: codex, connection: openai-team, model: m, prompt: Review., args: ["--config=model_provider=x"]}
`, wantErr: `with.args': ` + conflict + ` "--config"`},
		// codex reads -c as --config, which Dagu cannot tell from the letter.
		{name: "ArgsShortOption", yaml: `
steps:
  - action: harness.run
    with: {provider: codex, connection: openai-team, model: m, prompt: Review., args: ["-c", "model_provider=x"]}
`, wantErr: `with.args': option_conflict: Dagu cannot tell whether the short option "-c"`},
		{name: "StepContainer", yaml: `
steps:
  - action: harness.run
    container: {image: alpine}
    with: {provider: claude, connection: openai-team, model: m, prompt: Review.}
`, wantErr: "a harness.run step that runs in a container cannot use model connection"},
		{name: "DAGContainer", yaml: `
container: {image: alpine}
llm: {connection: openai-team, model: m}
steps:
  - action: harness.run
    with: {provider: claude, connection: openai-team, prompt: Review.}
`, wantErr: "option_conflict: a harness.run step that runs in a container"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}
