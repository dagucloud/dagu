// Copyright The Dagu Authors
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/dagucloud/dagu/v3/internal/ir"
	"github.com/dagucloud/dagu/v3/internal/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const trustSecrets = `
secrets:
  - name: GIT_TOKEN
    provider: env
    key: SRC_GIT_TOKEN
  - name: API_KEY
    provider: env
    key: SRC_API_KEY
`

// Spec 103, "Errors": each case that dagu validate rejects for the key
// secrets.
func TestStepTrustValidation(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		yaml  string
		wants []string
	}{
		{
			name: "undeclared secret",
			yaml: trustSecrets + `
steps:
  - id: push
    secrets: [NOPE]
    run: echo hi
`,
			wants: []string{`step "push"`, `"NOPE"`, "does not declare"},
		},
		{
			name: "duplicate secret",
			yaml: trustSecrets + `
steps:
  - id: push
    secrets: [GIT_TOKEN, GIT_TOKEN]
    run: echo hi
`,
			wants: []string{`step "push"`, `"GIT_TOKEN"`, "occurs two times"},
		},
		{
			name: "reference to a secret that the step does not get",
			yaml: trustSecrets + `
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: echo ${GIT_TOKEN} ${API_KEY}
`,
			wants: []string{`field 'steps[0].run': step "push" refers to the secret "API_KEY", which it does not get`},
		},
		{
			name: "reference in a step with no list",
			yaml: trustSecrets + `
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: echo ok
  - id: other
    env:
      - TOKEN: ${env.GIT_TOKEN}
    run: echo $TOKEN
`,
			wants: []string{`step "other"`, `"GIT_TOKEN"`},
		},
		{
			// Dagu expands the source variable of an env secret from its own
			// process environment, so the step would get the secret.
			name: "source variable of a secret in a step that does not list it",
			yaml: trustSecrets + `
steps:
  - id: deploy
    secrets: [API_KEY]
    run: ./deploy.sh
  - id: test
    action: exec
    with:
      command: ./run-tests
      args: ["--token", "${SRC_API_KEY}"]
`,
			wants: []string{`step "test" refers to the variable "SRC_API_KEY", the source of the secret "API_KEY", which it does not get; add API_KEY to the secrets of the step`},
		},
		{
			name: "secret in a step of foreach.steps",
			yaml: trustSecrets + `
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: git push origin HEAD
  - id: each
    foreach:
      items: [a]
      steps:
        - run: echo "$GIT_TOKEN"
`,
			wants: []string{`refers to the secret "GIT_TOKEN", which it does not get; a step of foreach.steps gets no secret`},
		},
		{
			name: "secret name with spaces",
			yaml: trustSecrets + `
steps:
  - id: push
    secrets: [" GIT_TOKEN"]
    run: echo hi
`,
			wants: []string{`the list secrets names " GIT_TOKEN", which the secrets block of the DAG does not declare`},
		},
		{
			name: "secrets in defaults",
			yaml: trustSecrets + `
defaults:
  secrets: [GIT_TOKEN]
steps:
  - run: echo hi
`,
			wants: []string{"defaults.secrets", `the key "secrets" is not valid in defaults; set it on each step`},
		},
		{
			name: "secrets on a foreach body step",
			yaml: trustSecrets + `
steps:
  - id: each
    foreach:
      items: [a, b]
      steps:
        - id: body
          secrets: [GIT_TOKEN]
          run: echo ${foreach.item}
`,
			wants: []string{"foreach.steps[0].secrets", `the key "secrets" is not valid in a step of foreach.steps`},
		},
		{
			// The step decoder matches keys in any letter case.
			name: "secrets in another case on a foreach body step",
			yaml: trustSecrets + `
steps:
  - id: each
    foreach:
      items: [a]
      steps:
        - Secrets: [GIT_TOKEN]
          run: echo "$GIT_TOKEN"
`,
			wants: []string{"foreach.steps[0].Secrets", `the key "Secrets" is not valid in a step of foreach.steps`},
		},
		{
			// The list comes from the template of a custom action, so the body
			// step has no key of its own.
			name: "secrets from an action template on a foreach body step",
			yaml: trustSecrets + `
actions:
  myorg.push:
    input_schema: {type: object}
    template:
      secrets: [GIT_TOKEN]
      run: git push origin HEAD
steps:
  - id: each
    foreach:
      items: [a]
      steps:
        - action: myorg.push
`,
			wants: []string{"steps[0].foreach.steps[0].secrets", `the key "secrets" is not valid in a step of foreach.steps`},
		},
		{
			name: "secrets on a foreach step",
			yaml: trustSecrets + `
steps:
  - id: each
    secrets: [GIT_TOKEN]
    foreach:
      items: [a]
      steps:
        - run: echo hi
`,
			wants: []string{"steps[0].secrets", "a foreach step runs no process and the steps of foreach.steps get no secret"},
		},
		{
			name: "secret in a precondition of a foreach step",
			yaml: trustSecrets + `
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: git push
  - id: each
    preconditions:
      - condition: test -n "$GIT_TOKEN"
    foreach:
      items: [a]
      steps:
        - run: echo hi
`,
			wants: []string{"steps[1].preconditions[0]", `step "each" refers to the secret "GIT_TOKEN", but a foreach step gets no secret`},
		},
		{
			// A foreach step passes its env to each body step, which gets no
			// secret.
			name: "secret in the env of a foreach step",
			yaml: trustSecrets + `
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: git push
  - id: each
    env:
      - TOKEN: ${GIT_TOKEN}
    foreach:
      items: [a]
      steps:
        - run: echo "$TOKEN"
`,
			wants: []string{"steps[1].env[0]", `step "each" passes the secret "GIT_TOKEN" to the steps of foreach.steps, which get no secret`},
		},
		{
			// Each body step reads its item as ${foreach.item}.
			name: "secret in the items of a foreach step",
			yaml: trustSecrets + `
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: git push
  - id: each
    foreach:
      items: ["${GIT_TOKEN}"]
      steps:
        - run: git push "https://bot:${foreach.item}@github.com/org/repo.git"
`,
			wants: []string{"steps[1].foreach.items[0]", `step "each" passes the secret "GIT_TOKEN" to the steps of foreach.steps`},
		},
		{
			// Each body step reads its key as ${foreach.key}.
			name: "secret in the key of a foreach step",
			yaml: trustSecrets + `
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: git push
  - id: each
    foreach:
      items: [a]
      key: ${GIT_TOKEN}
      steps:
        - run: echo "${foreach.key}"
`,
			wants: []string{"steps[1].foreach.key", `step "each" passes the secret "GIT_TOKEN" to the steps of foreach.steps`},
		},
		{
			// A harness step resolves the connection settings of a remote
			// definition with its own secrets.
			name: "secret in a remote harness that the step does not get",
			yaml: trustSecrets + `
harnesses:
  adapter:
    protocol: acp
    transport: websocket
    url: wss://agent.example/acp
    cwd: /remote/workspace
    headers:
      Authorization: Bearer ${API_KEY}
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: echo hi
  - id: ask
    action: harness.run
    with:
      provider: adapter
      prompt: hello
`,
			wants: []string{"harnesses.adapter.headers.Authorization", `step "ask" uses the harness "adapter", which refers to the secret "API_KEY"`},
		},
		{
			name: "source variable of a secret in a remote harness of a foreach body step",
			yaml: trustSecrets + `
harnesses:
  adapter:
    protocol: acp
    transport: websocket
    url: wss://agent.example/acp
    cwd: /remote/workspace
    headers:
      Authorization: Bearer ${SRC_API_KEY}
steps:
  - id: push
    secrets: [API_KEY]
    run: echo hi
  - id: each
    foreach:
      items: [a]
      steps:
        - action: harness.run
          with:
            provider: adapter
            prompt: hello
`,
			wants: []string{"harnesses.adapter.headers.Authorization",
				`which refers to the variable "SRC_API_KEY", the source of the secret "API_KEY"; a step of foreach.steps gets no secret`},
		},
		{
			// The DAG container env reaches each step that runs in the
			// container.
			name: "secret in the DAG container env",
			yaml: trustSecrets + `
container:
  image: alpine/git
  env:
    - TOKEN: ${GIT_TOKEN}
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: git push origin HEAD
  - id: test
    run: env
`,
			wants: []string{`field 'container.env[0]': the field reaches every step, so in a DAG with step scope it cannot refer to the secret "GIT_TOKEN"`},
		},
		{
			name: "secret in the DAG env",
			yaml: trustSecrets + `
env:
  - TOKEN: ${API_KEY}
steps:
  - id: push
    secrets: [API_KEY]
    run: echo hi
`,
			wants: []string{`field 'env[0]'`, `cannot refer to the secret "API_KEY"`},
		},
		{
			// The remote shell runs the command of each step.
			name: "secret in the shell of the DAG ssh",
			yaml: trustSecrets + `
ssh:
  user: deploy
  host: example.com
  shell: bash --rcfile /etc/${GIT_TOKEN}
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: echo hi
`,
			wants: []string{`field 'ssh.shell'`, `cannot refer to the secret "GIT_TOKEN"`},
		},
		{
			// A DAG precondition runs outside any step, so it gets no secret.
			name: "secret in a DAG precondition command",
			yaml: trustSecrets + `
preconditions:
  - condition: test -n "${API_KEY}"
steps:
  - id: push
    secrets: [API_KEY]
    run: echo hi
`,
			wants: []string{`field 'preconditions[0].condition': a DAG precondition runs in no step, so in a DAG with step scope it cannot refer to the secret "API_KEY"`},
		},
		{
			name: "secret in a value a DAG precondition evaluates",
			yaml: trustSecrets + `
preconditions:
  - condition: "${API_KEY}"
    expected: "re:.+"
steps:
  - id: push
    secrets: [API_KEY]
    run: echo hi
`,
			wants: []string{`field 'preconditions[0].condition'`, `cannot refer to the secret "API_KEY"`},
		},
		{
			// Loading reads the source variable from the process environment.
			name: "source variable of a secret in the DAG env",
			yaml: trustSecrets + `
env:
  - TOKEN: ${SRC_API_KEY}
steps:
  - id: push
    secrets: [API_KEY]
    run: echo hi
`,
			wants: []string{`field 'env[0]': the field reaches every step, so in a DAG with step scope it cannot refer to the variable "SRC_API_KEY", the source of the secret "API_KEY"`},
		},
		{
			name: "secret in a DAG param and in the eval of one",
			yaml: trustSecrets + `
params:
  - TOKEN: ${GIT_TOKEN}
  - name: DIR
    eval: "/tmp/${API_KEY}"
steps:
  - id: push
    secrets: [GIT_TOKEN, API_KEY]
    run: echo hi
`,
			wants: []string{`field 'params[0]': the field reaches every step, so in a DAG with step scope it cannot refer to the secret "GIT_TOKEN"`,
				`field 'params[1].eval'`, `cannot refer to the secret "API_KEY"`},
		},
		{
			// The model reads llm.system and the task descriptions.
			name: "secret in the prompt texts of an agent DAG",
			yaml: trustSecrets + `
type: agent
llm:
  provider: anthropic
  model: claude-opus-5
  system: Use the token ${GIT_TOKEN}.
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: git push origin HEAD
tasks:
  - name: pushed
    description: The branch is pushed with ${env.SRC_API_KEY}.
`,
			wants: []string{
				`field 'llm.system': the model reads this text, so in an agent DAG with step scope it cannot refer to the secret "GIT_TOKEN"`,
				`field 'tasks[0].description': the model reads this text, so in an agent DAG with step scope it cannot refer to the variable "SRC_API_KEY", the source of the secret "API_KEY"`,
			},
		},
		{
			name: "secret in the llm block of an agent DAG",
			yaml: trustSecrets + `
type: agent
llm:
  provider: openai
  model: gpt-5
  base_url: https://${API_KEY}@llm.example.com/v1
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: git push origin HEAD
tasks:
  - name: pushed
    description: The branch is pushed.
`,
			wants: []string{`field 'llm.base_url': the agent gets no secret; only the model call reads the key that api_key_name names, so in an agent DAG with step scope it cannot refer to the secret "API_KEY"`},
		},
		{
			name: "secrets on an agent.run step with a CLI provider",
			yaml: trustSecrets + `
steps:
  - id: code
    action: agent.run
    secrets: [API_KEY]
    with:
      prompt: hello
      provider: claude
`,
			wants: []string{"field 'steps[0].secrets'", `agent.run step "code" gets no secret, so it cannot have the key secrets`},
		},
		{
			name: "agent.run in a step of foreach.steps",
			yaml: `
steps:
  - id: each
    foreach:
      items: [a, b]
      steps:
        - id: item
          action: agent.run
          with: { provider: claude, prompt: "check ${foreach.item}" }
`,
			wants: []string{"field 'steps[0].foreach.steps[0].action': agent.run is not supported in a step of foreach.steps"},
		},
		{
			name: "secrets is a list",
			yaml: trustSecrets + `
steps:
  - id: push
    secrets: GIT_TOKEN
    run: echo hi
`,
			wants: []string{"secrets"},
		},
		{
			name: "agent.run in a DAG with a container",
			yaml: `
container: { image: alpine }
steps:` + trustAgentStep + `
`,
			wants: []string{"field 'steps[0].action'", `agent.run step "code" cannot run in the container of the DAG`},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := spec.LoadYAML(t.Context(), []byte(tc.yaml))
			require.Error(t, err)
			for _, want := range tc.wants {
				assert.Contains(t, err.Error(), want)
			}
		})
	}
}

// Loading resolves the DAG env from the process environment, which an env
// secret reads. The check sees the env as written, so a reference to such a
// secret is refused even when the process holds its value. No t.Parallel:
// the test sets a process variable.
func TestStepTrustDAGEnvFromProcess(t *testing.T) {
	t.Setenv("STEP_TRUST_TOKEN", "process-value")

	_, err := spec.LoadYAML(t.Context(), []byte(`
secrets:
  - name: STEP_TRUST_TOKEN
    provider: env
    key: STEP_TRUST_TOKEN
env:
  - PLAIN: plain
  - TOKEN: ${STEP_TRUST_TOKEN}
steps:
  - id: push
    secrets: [STEP_TRUST_TOKEN]
    run: echo hi
`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `field 'env[1]': the field reaches every step, so in a DAG with step scope it cannot refer to the secret "STEP_TRUST_TOKEN"`)
}

// The env of the base config reaches every step too, so the check sees it as
// written, wherever the base config comes from. No t.Parallel: the test sets a
// process variable.
func TestStepTrustBaseEnvFromProcess(t *testing.T) {
	t.Setenv("STEP_TRUST_SRC", "process-value")

	const (
		alias   = "env:\n  - ALIAS: ${STEP_TRUST_SRC}\n"
		secrets = "secrets:\n  - {name: TOKEN, provider: env, key: STEP_TRUST_SRC}\n"
		scoped  = "steps:\n  - id: push\n    secrets: [TOKEN]\n    run: echo hi\n"
	)
	file := func(t *testing.T, content string) string {
		t.Helper()
		path := filepath.Join(t.TempDir(), "base.yaml")
		require.NoError(t, os.WriteFile(path, []byte(content), 0600))
		return path
	}

	for _, tc := range []struct {
		name string
		yaml string
		opts func(t *testing.T) []spec.LoadOption
		want string
	}{
		{
			name: "base env",
			yaml: secrets + scoped,
			opts: func(t *testing.T) []spec.LoadOption {
				return []spec.LoadOption{spec.WithBaseConfig(file(t, alias))}
			},
			want: "env[0]",
		},
		{
			name: "secret of the base config",
			yaml: scoped,
			opts: func(t *testing.T) []spec.LoadOption {
				return []spec.LoadOption{spec.WithBaseConfig(file(t, alias+secrets))}
			},
			want: "env[0]",
		},
		{
			name: "alias of an alias",
			yaml: secrets + "env:\n  - AGAIN: ${ALIAS}\n" + scoped,
			opts: func(t *testing.T) []spec.LoadOption {
				return []spec.LoadOption{spec.WithBaseConfig(file(t, alias))}
			},
			want: "env[0]",
		},
		{
			name: "own env after base env",
			yaml: secrets + alias + scoped,
			opts: func(t *testing.T) []spec.LoadOption {
				return []spec.LoadOption{spec.WithBaseConfig(file(t, "env:\n  - PLAIN: plain\n"))}
			},
			want: "env[1]",
		},
		{
			name: "base configs of a migrated namespace",
			yaml: secrets + scoped,
			opts: func(t *testing.T) []spec.LoadOption {
				return []spec.LoadOption{spec.WithBaseConfigFallback(file(t, "env:\n  - PLAIN: plain\n"), file(t, alias))}
			},
			want: "env[1]",
		},
		{
			name: "base config that a worker gets",
			yaml: secrets + scoped,
			opts: func(*testing.T) []spec.LoadOption {
				return []spec.LoadOption{spec.WithBaseConfigContent([]byte(alias))}
			},
			want: "env[0]",
		},
		{
			name: "local child DAG",
			yaml: "steps:\n  - run: echo hi\n---\nname: child\n" + secrets + scoped,
			opts: func(t *testing.T) []spec.LoadOption {
				return []spec.LoadOption{spec.WithBaseConfig(file(t, alias))}
			},
			want: "env[0]",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := spec.LoadYAML(t.Context(), []byte(tc.yaml), tc.opts(t)...)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "field '"+tc.want+`': the field reaches every step, so in a DAG with step scope it cannot refer to the variable "STEP_TRUST_SRC", the source of the secret "TOKEN"`)
		})
	}

	// An agent.run step gets no secret, so it needs no list for the check.
	t.Run("agent.run step without step scope", func(t *testing.T) {
		_, err := spec.LoadYAML(t.Context(), []byte(secrets+"steps:\n  - action: agent.run\n    with: {prompt: hello, provider: claude}\n"), spec.WithBaseConfigContent([]byte(alias)))
		require.Error(t, err)
		assert.Contains(t, err.Error(), `field 'env[0]': the field reaches every step, so in a DAG with an agent.run step it cannot refer to the variable "STEP_TRUST_SRC", the source of the secret "TOKEN"`)
	})

	t.Run("no step scope", func(t *testing.T) {
		dag, err := spec.LoadYAML(t.Context(), []byte(secrets+"steps:\n  - run: echo hi\n"), spec.WithBaseConfigContent([]byte(alias)))
		require.NoError(t, err)
		assert.Contains(t, dag.Env, "ALIAS=process-value")
	})
}

// A param of the base config reaches every step also when the DAG has params of
// its own.
func TestStepTrustBaseParams(t *testing.T) {
	t.Parallel()

	_, err := spec.LoadYAML(t.Context(), []byte(trustSecrets+`
params:
  - OWN: own
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: echo hi
`), spec.WithBaseConfigContent([]byte(`
params:
  - name: ALIAS
    eval: ${SRC_GIT_TOKEN}
`)))
	require.Error(t, err)
	assert.Contains(t, err.Error(), `field 'params[0].eval': the field reaches every step, so in a DAG with step scope it cannot refer to the variable "SRC_GIT_TOKEN", the source of the secret "GIT_TOKEN"`)
}

// The loader keeps the list and computes the step scope once.
func TestStepTrustBuild(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(trustSecrets+`
steps:
  - id: clone
    secrets: [GIT_TOKEN]
    run: echo "$GIT_TOKEN" > /dev/null
  - id: plain
    depends: [clone]
    run: echo plain
handler_on:
  exit:
    secrets: [API_KEY]
    run: echo "${API_KEY}" > /dev/null
`))
	require.NoError(t, err)
	assert.True(t, dag.SecretStepScope)
	require.Len(t, dag.Steps, 2)
	assert.Equal(t, []string{"GIT_TOKEN"}, dag.Steps[0].Secrets)
	assert.Nil(t, dag.Steps[1].Secrets)
	require.NotNil(t, dag.HandlerOn.Exit)
	assert.Equal(t, []string{"API_KEY"}, dag.HandlerOn.Exit.Secrets)

	assert.False(t, dag.SecretScopeOf(dag.Steps[1]).Allows("GIT_TOKEN"), "a step with no list gets no secret")
	assert.True(t, dag.SecretScopeOf(dag.Steps[0]).Allows("GIT_TOKEN"))
	assert.False(t, dag.SecretScopeOf(dag.Steps[0]).Allows("API_KEY"))
}

// An output of an agent.run step is an ordinary step output: a later step
// reads it in its command and its condition, in the with of an action, and
// in the prompt and a fixed tool input of another agent.run step.
func TestAgentOutputIsAnOrdinaryOutput(t *testing.T) {
	t.Parallel()

	_, err := loadAgentRun(t, t.TempDir(), `
steps:
  - id: verify
    action: agent.run
    with: { provider: claude, prompt: hello }
    outputs:
      - name: verdict
  - id: probe
    action: agent.run
    with: { provider: claude, prompt: hello }
    output: PROBE
  - id: gate
    depends: [verify, probe]
    preconditions:
      - condition: test ${steps.verify.outputs.verdict} = pass
    run: echo ${steps.verify.outputs.verdict} ${PROBE}
  - id: post
    depends: [verify]
    action: http.request
    with:
      method: POST
      url: https://example.com/hook
      body: ${steps.verify.outputs.verdict}
  - id: judge
    depends: [verify]
    action: agent.run
    with:
      provider: claude
      prompt: "Judge ${steps.verify.outputs.verdict}."
      dags:
        - name: lookup
          params:
            ID: ${steps.verify.outputs.verdict}
`)
	require.NoError(t, err)
}

// Spec 032, "Secrets": in an agent DAG, an action gets the secrets of its
// list, and the agent gets none.
func TestStepTrustAgentDAG(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(trustSecrets+`
type: agent
llm:
  provider: openai
  model: gpt-5
  api_key_name: API_KEY
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: git push https://${GIT_TOKEN}@example.com/repo HEAD
  - id: check
    run: echo check
tasks:
  - name: pushed
    description: The branch is pushed.
`))
	require.NoError(t, err)
	assert.True(t, dag.SecretStepScope)
	assert.True(t, dag.SecretScopeOf(dag.Steps[0]).Allows("GIT_TOKEN"))
	assert.False(t, dag.SecretScopeOf(dag.Steps[0]).Allows("API_KEY"), "an action does not get the model key")
	assert.False(t, dag.SecretScopeOf(dag.Steps[1]).Allows("GIT_TOKEN"))
	agent := dag.AgentStep()
	require.NotNil(t, agent)
	assert.False(t, dag.SecretScopeOf(*agent).Allows("API_KEY"), "the agent step gets no secret")
}

// A DAG with no list keeps Spec 069: each step gets each secret, and a
// reference to a secret is valid in each step.
func TestStepTrustNoStepScope(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(trustSecrets+`
preconditions:
  - condition: test -n "${API_KEY}"
steps:
  - id: a
    run: echo ${GIT_TOKEN} ${API_KEY} > /dev/null
`))
	require.NoError(t, err)
	assert.False(t, dag.SecretStepScope)
	assert.True(t, dag.SecretScopeOf(dag.Steps[0]).Allows("GIT_TOKEN"))
}

// An empty list makes the step scope: the step gets no secret.
func TestStepTrustEmptyList(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(trustSecrets+`
steps:
  - id: a
    secrets: []
    run: echo hi
`))
	require.NoError(t, err)
	assert.True(t, dag.SecretStepScope)
	assert.False(t, dag.SecretScopeOf(dag.Steps[0]).Allows("GIT_TOKEN"))
}

// Spec 103, "Step scope": a DAG-level value that only Dagu reads, such as the
// SMTP login or the SSH login, may refer to a secret that no step lists.
func TestStepTrustDAGOnlyFields(t *testing.T) {
	t.Parallel()

	_, err := spec.LoadYAML(t.Context(), []byte(trustSecrets+`
smtp:
  host: smtp.example.com
  port: "587"
  username: bot
  password: ${API_KEY}
ssh:
  user: deploy
  host: example.com
  password: ${API_KEY}
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: echo hi
`))
	require.NoError(t, err)
}

// Spec 103, "Resolution": in a DAG with step scope, a registry secret that a
// DAG-level field that only Dagu reads refers to resolves when the run starts.
// Any other registry secret comes when a step that lists it starts. The
// stored DAG keeps the decision, so the coordinator, which does not store the
// SMTP and SSH logins, decides the same.
func TestStepTrustRunStartSecrets(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(trustSecrets+`
  - name: REG
    ref: prod/reg
  - name: SMTP_PASS
    ref: prod/smtp
  - name: SSH_PASS
    ref: prod/ssh
  - name: OTEL_TOKEN
    ref: prod/otel
smtp:
  host: smtp.example.com
  port: "587"
  username: bot
  password: ${SMTP_PASS}
ssh:
  user: deploy
  host: example.com
  password: ${SSH_PASS}
otel:
  enabled: true
  endpoint: collector.example.com:4317
  headers:
    Authorization: Bearer ${OTEL_TOKEN}
steps:
  - id: push
    secrets: [REG, SMTP_PASS]
    run: echo hi
`))
	require.NoError(t, err)
	assert.Equal(t, []string{"OTEL_TOKEN", "SMTP_PASS", "SSH_PASS"}, dag.RunStartSecrets)

	data, err := json.Marshal(dag)
	require.NoError(t, err)
	var stored ir.DAG
	require.NoError(t, json.Unmarshal(data, &stored))
	for _, d := range []*ir.DAG{dag, &stored} {
		assert.True(t, d.StepFetchesSecret("REG"))
		assert.False(t, d.StepFetchesSecret("SMTP_PASS"))
		assert.False(t, d.StepFetchesSecret("SSH_PASS"))
		assert.False(t, d.StepFetchesSecret("OTEL_TOKEN"))
		assert.False(t, d.StepFetchesSecret("API_KEY"), "a provider secret resolves at the run start")
	}
}

// Spec 032, "Secrets": no step lists the model key of an agent DAG, since only
// the model call reads it, so a worker resolves it when the run starts. The
// model key is api_key_name, or else the default variable of the provider, or
// of each provider when the provider is a reference.
func TestStepTrustAgentModelKey(t *testing.T) {
	t.Parallel()

	const secrets = `
type: agent
params:
  - PROVIDER: openai
secrets:
  - name: OPENAI_API_KEY
    ref: prod/openai
  - name: ANTHROPIC_API_KEY
    ref: prod/anthropic
  - name: CLAUDE_KEY
    ref: prod/claude
  - name: GIT_TOKEN
    ref: prod/git
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: git push origin HEAD
tasks:
  - name: pushed
    description: The branch is pushed.
`
	for _, tc := range []struct {
		name string
		llm  string
		want []string
	}{
		{
			name: "api_key_name or the default of the provider",
			llm: `
llm:
  model:
    - provider: openai
      name: gpt-5
    - provider: anthropic
      name: claude-opus-5
      api_key_name: CLAUDE_KEY
`,
			want: []string{"CLAUDE_KEY", "OPENAI_API_KEY"},
		},
		{
			name: "provider given as a reference",
			llm: `
llm:
  model:
    - provider: ${params.PROVIDER}
      name: some-model
`,
			want: []string{"ANTHROPIC_API_KEY", "OPENAI_API_KEY"},
		},
		{
			name: "shared api_key_name on an entry of the model list",
			llm: `
llm:
  api_key_name: CLAUDE_KEY
  model:
    - provider: openai
      name: gpt-5
`,
			want: []string{"CLAUDE_KEY"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dag, err := spec.LoadYAML(t.Context(), []byte(secrets+tc.llm))
			require.NoError(t, err)
			assert.Equal(t, tc.want, dag.RunStartSecrets)
			assert.True(t, dag.StepFetchesSecret("GIT_TOKEN"))
		})
	}
}

// A harness step that lists the secret of its remote definition may use it.
func TestStepTrustHarnessListsSecret(t *testing.T) {
	t.Parallel()

	_, err := spec.LoadYAML(t.Context(), []byte(trustSecrets+`
harnesses:
  adapter:
    protocol: acp
    transport: websocket
    url: wss://agent.example/acp
    cwd: /remote/workspace
    headers:
      Authorization: Bearer ${API_KEY}
steps:
  - id: ask
    secrets: [API_KEY]
    action: harness.run
    with:
      provider: adapter
      prompt: hello
`))
	require.NoError(t, err)
}

const trustAgentStep = `
  - id: code
    action: agent.run
    with:
      prompt: hello
      provider: claude
`

// In a DAG with an agent.run step and no secrets list, a step other than the
// agent step gets each secret, also in the body of a nested foreach step.
// The DAG env reaches the agent step, so it gets none (Spec 103).
func TestStepTrustAgentRunWithoutStepScope(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), trustSecrets+"steps:"+trustAgentStep+`
  - id: push
    run: git push https://${GIT_TOKEN}@example.com/repo HEAD
  - id: outer
    foreach:
      items: [a]
      steps:
        - id: inner
          foreach:
            items: [b]
            steps:
              - id: leaf
                run: echo ${API_KEY} > /dev/null
`)
	require.NoError(t, err)
	assert.False(t, dag.SecretStepScope)
	assert.False(t, dag.SecretScopeOf(dag.Steps[0]).Allows("GIT_TOKEN"), "the agent.run step gets no secret")
	assert.True(t, dag.SecretScopeOf(dag.Steps[1]).Allows("GIT_TOKEN"))

	_, err = loadAgentRun(t, t.TempDir(), trustSecrets+"env:\n  - TOKEN: ${GIT_TOKEN}\nsteps:"+trustAgentStep)
	require.Error(t, err)
	assert.Contains(t, err.Error(), `field 'env[0]': the field reaches every step, so in a DAG with an agent.run step it cannot refer to the secret "GIT_TOKEN"`)
}

// The loader reports the errors of Spec 103 in the order of the steps, each
// step with its own errors together.
func TestStepTrustErrorOrder(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), trustSecrets+`
steps:
  - id: push
    action: agent.run
    secrets: [GIT_TOKEN]
    output: VERDICT
    with: { provider: claude, prompt: hello }
  - id: gate
    secrets: [NOPE, API_KEY, API_KEY]
    run: echo ${push.output} ${GIT_TOKEN}
`)
	require.Error(t, err)
	var got []string
	for _, buildErr := range dag.BuildErrors {
		got = append(got, buildErr.Error())
	}
	assert.Equal(t, []string{
		`field 'steps[0].secrets': agent.run step "push" gets no secret, so it cannot have the key secrets (value: [GIT_TOKEN])`,
		`field 'steps[1].secrets': step "gate": the list secrets names "NOPE", which the secrets block of the DAG does not declare (value: NOPE)`,
		`field 'steps[1].secrets': step "gate": the secret "API_KEY" occurs two times in the list secrets (value: API_KEY)`,
		`field 'steps[1].run': step "gate" refers to the secret "GIT_TOKEN", which it does not get; add GIT_TOKEN to the secrets of the step`,
	}, got)
}

// agent.run in a DAG of type: agent gets an error that names the action, and
// the other steps of that DAG keep the key as the only source of their trust.
func TestStepTrustAgentRunInAgentDAG(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), `
type: agent
llm:
  provider: anthropic
  model: claude-opus-5
steps:
  - id: review
    action: agent.run
    with: { provider: claude, connection: anthropic-main, model: claude-sonnet-4-6, prompt: review }
  - id: check
    run: ./check.sh
tasks:
  - name: done
    description: The review is done.
`)
	require.Error(t, err)
	var got []string
	for _, buildErr := range dag.BuildErrors {
		got = append(got, buildErr.Error())
	}
	assert.Equal(t, []string{
		"field 'steps[0].action': agent.run is not supported in a DAG of type: agent",
	}, got)
}
