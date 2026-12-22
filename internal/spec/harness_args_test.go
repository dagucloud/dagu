// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/dagucloud/dagu/v2/internal/spec"
)

func TestHarnessArgs(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(context.Background(), []byte(`
harness:
  provider: claude
  model: sonnet
  args: ["--verbose"]
harnesses:
  my_agent:
    binary: my-agent
    option_flags: {model: --llm}
steps:
  - id: inherit
    action: harness.run
    with:
      prompt: Review.
  - id: replace
    action: harness.run
    with:
      prompt: Review.
      args: ["--max-turns", "007"]
  - id: custom
    action: harness.run
    with:
      provider: my_agent
      model: small
      prompt: Review.
      args: []
`))
	require.NoError(t, err)
	require.Len(t, dag.Steps, 3)

	assert.Equal(t, []any{"--verbose"}, dag.Steps[0].ExecutorConfig.Config["args"])
	assert.Equal(t, "sonnet", dag.Steps[0].ExecutorConfig.Config["model"])
	// The step's own args replace those of the defaults, as written.
	assert.Equal(t, []any{"--max-turns", "007"}, dag.Steps[1].ExecutorConfig.Config["args"])
	assert.Equal(t, "sonnet", dag.Steps[1].ExecutorConfig.Config["model"])
	assert.Equal(t, "small", dag.Steps[2].ExecutorConfig.Config["model"])
}

func TestHarnessArgsErrors(t *testing.T) {
	t.Parallel()

	const secret = "dummy-secret"
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{
			name: "FlagKey",
			want: "field 'with.api_key': beside args, pass each option of the CLI in args",
			yaml: `
steps:
  - action: harness.run
    with: {provider: claude, prompt: Review., api_key: dummy-secret, args: ["--verbose"]}
`,
		},
		{
			// The value that a key holds after "=" stays out of the error.
			name: "FlagKeyWithValue",
			want: "field 'with.api-key=<value>': beside args",
			yaml: `
steps:
  - action: harness.run
    with: {provider: claude, prompt: Review., "api-key=dummy-secret": true, args: []}
`,
		},
		{
			name: "FallbackFlagKey",
			want: "field 'with.fallback[0].api_key': beside args",
			yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review.
      fallback: [{provider: codex, api_key: dummy-secret, args: []}]
`,
		},
		{
			name: "DefaultsFlagKey",
			want: "field 'harness.api_key': beside args",
			yaml: `
harness: {provider: claude, api_key: dummy-secret, args: []}
steps:
  - action: harness.run
    with: {prompt: Review.}
`,
		},
		{
			// Only the with of a step takes stdin as an input.
			name: "FallbackInput",
			want: "field 'with.fallback[0].stdin': beside args",
			yaml: `
steps:
  - action: harness.run
    with:
      provider: claude
      prompt: Review.
      fallback: [{provider: codex, stdin: dummy-secret, args: []}]
`,
		},
		{
			name: "DefaultsProviderRule",
			want: `field 'harness': harness: session is an option of an ACP agent`,
			yaml: `
harness: {provider: claude, session: s1, args: ["--token", "dummy-secret"]}
steps:
  - action: harness.run
    with: {prompt: Review.}
`,
		},
		{
			name: "NotList",
			want: "field 'with.args': args must be a list of strings",
			yaml: `
steps:
  - action: harness.run
    with: {provider: claude, prompt: Review., args: dummy-secret}
`,
		},
		{
			name: "NotString",
			want: "field 'with.args': args[1] must be a string; quote it",
			yaml: `
steps:
  - action: harness.run
    with: {provider: claude, prompt: Review., args: ["--max-turns", 5]}
`,
		},
		{
			name: "CustomModel",
			want: `the harnesses entry "my_agent" maps no flag for model`,
			yaml: `
harnesses:
  my_agent: {binary: my-agent}
steps:
  - action: harness.run
    with: {provider: my_agent, model: dummy-secret, prompt: Review., args: []}
`,
		},
		{
			name: "CustomConnection",
			want: `provider "my_agent" is an entry of harnesses, which has no model adapter`,
			yaml: `
harnesses:
  my_agent: {binary: my-agent, option_flags: {connection: --connection}}
steps:
  - action: harness.run
    with: {provider: my_agent, connection: dummy-secret, prompt: Review., args: []}
`,
		},
		{
			name: "SessionOnCLI",
			want: `session is an option of an ACP agent, which provider "claude" is not`,
			yaml: `
steps:
  - action: harness.run
    with: {provider: claude, session: dummy-secret, prompt: Review., args: []}
`,
		},
		{
			// An attempt follows the rules of args also when the defaults
			// give it args.
			name: "InheritedArgs",
			want: `the harnesses entry "my_agent" maps no flag for effort`,
			yaml: `
harness: {provider: my_agent, args: []}
harnesses:
  my_agent: {binary: my-agent}
steps:
  - action: harness.run
    with: {effort: dummy-secret, prompt: Review.}
`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := spec.LoadYAML(context.Background(), []byte(tt.yaml))
			require.ErrorContains(t, err, tt.want)
			assert.NotContains(t, err.Error(), secret)
		})
	}
}

func TestHarnessArgsDeprecation(t *testing.T) {
	t.Parallel()

	warnings := spec.DeprecatedSyntaxWarnings([]byte(`
harness:
  provider: codex
  full_auto: true
harnesses:
  my_agent: {binary: my-agent}
  claude: {binary: claude}
  gemini:
steps:
  - id: builtin
    action: harness.run
    with:
      provider: codex
      prompt: Review.
      max_turns: 5
      model: o3
      fallback:
        - provider: my_agent
          api_key: dummy-secret
  - id: replaced
    action: harness.run
    with: {provider: claude, prompt: Review., verbose: true}
  - id: args
    action: harness.run
    with: {provider: codex, prompt: Review., args: ["--max-turns", "5"]}
  - id: loop
    foreach:
      items: [one]
      steps:
        - id: nested
          action: harness.run
          with: {provider: gemini, prompt: Review., "api-key=dummy-secret": true}
  - id: reserved_name
    action: harness.run
    with: {provider: goose, prompt: Review., "provider=openai": true}
  - id: inherited
    action: harness.run
    with: {prompt: Review., session: s1}
  - id: custom
    action: harness.run
    with: {provider: my_agent, prompt: Review., connection: team, model: small}
  - id: off
    action: harness.run
    with:
      provider: codex
      prompt: Review.
      stdin: Context.
      verbose: false
      skip_git_repo_check: false
      fallback: [{provider: claude, stdin: Context.}]
  - id: managed
    action: harness.run
    with: {provider: opencode, prompt: Review., agent: build}
  - id: cli
    action: harness.run
    with: {provider: opencode, prompt: Review., agent: build, managed: false}
`))
	assert.Equal(t, []string{
		`DAG: harness.full_auto is deprecated. Pass "--full-auto" in args.`,
		`Step "builtin": with.max_turns is deprecated. Pass "--max-turns" in args.`,
		`Step "builtin": with.fallback[0].api_key is deprecated. Pass the option of the CLI in args.`,
		// An entry of harnesses named claude replaces the built-in CLI.
		`Step "replaced": with.verbose is deprecated. Pass the option of the CLI in args.`,
		// An entry without a definition leaves the built-in CLI in place.
		`Step "nested" in the foreach of Step "loop": with.api-key=<value> is deprecated. Pass "--api-key=<value>" in args.`,
		// The key passes the value after "=" with its flag, and the warning
		// redacts it, even when the name before "=" is reserved.
		`Step "reserved_name": with.provider=<value> is deprecated. Pass "--provider=<value>" in args.`,
		// A key of harness.run that the provider passes as a flag, here
		// codex of the defaults, is deprecated too.
		`Step "inherited": with.session is deprecated. Pass "--session" in args.`,
		`Step "custom": with.connection is deprecated. Pass the option of the CLI in args.`,
		`Step "custom": with.model is deprecated. Add model to the option_flags of harnesses.my_agent, or pass the option of the CLI in args.`,
		// false passes no option, unless it turns off a default of the CLI.
		`Step "off": with.skip_git_repo_check is deprecated. Args cannot turn off "--skip-git-repo-check", which the CLI gets by default.`,
		`Step "off": with.verbose is deprecated. Leave its option out of args.`,
		// stdin is an input only in the with of a step.
		`Step "off": with.fallback[0].stdin is deprecated. Pass the option of the CLI in args.`,
		// The managed server of opencode takes agent, which args cannot.
		`Step "cli": with.agent is deprecated. Pass "--agent" in args.`,
	}, warnings)

	// A step overrides a default session_config of either spelling.
	loaded, err := spec.LoadYAML(context.Background(), []byte(`
harness: {provider: claude, session-config: old}
steps:
  - action: harness.run
    with: {prompt: Review., session_config: new}
`))
	require.NoError(t, err)
	assert.Equal(t, "new", loaded.Steps[0].ExecutorConfig.Config["session_config"])
	assert.NotContains(t, loaded.Steps[0].ExecutorConfig.Config, "session-config")

	// Beside args of the defaults, the load refuses such a key instead.
	assert.Empty(t, spec.DeprecatedSyntaxWarnings([]byte(`
harness: {provider: claude, args: []}
steps:
  - action: harness.run
    with: {prompt: Review., session: s1}
`)))
}
