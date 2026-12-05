// Copyright (C) 2026 Yota Hamada
// SPDX-License-Identifier: GPL-3.0-or-later

package spec_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/dagucloud/dagu/v2/internal/ir"
	"github.com/dagucloud/dagu/v2/internal/spec"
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

// secretsUntrustedDefaultError is the error of Spec 103 for a step that lists
// secrets and is untrusted by default.
const secretsUntrustedDefaultError = "step lists secrets but is untrusted by default in a DAG that has an agent.run step; " +
	"add untrusted: false to run it as the process user, or remove the secrets"

// Spec 103, "Errors": each case that dagu validate rejects for the keys
// secrets and untrusted.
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
			wants: []string{`untrusted step "code"`, "cannot have the key secrets"},
		},
		{
			name: "output of an agent.run step with a CLI provider in a script",
			yaml: `
steps:
  - id: code
    action: agent.run
    with:
      prompt: hello
      provider: claude
  - id: gate
    depends: [code]
    untrusted: false
    script: |
      echo ${code.outputs.tool_calls}
`,
			wants: []string{`step "gate"`, `data of the untrusted step "code"`},
		},
		{
			name: "output of a step that is untrusted by default, in the command of a trusted step",
			yaml: `
steps:
  - id: code
    action: agent.run
    with:
      prompt: hello
      provider: claude
  - id: verify
    depends: [code]
    run: echo "verdict=ok" > "$DAGU_OUTPUT_FILE"
    outputs:
      - name: verdict
  - id: gate
    depends: [verify]
    untrusted: false
    run: echo '${steps.verify.outputs.verdict}'
`,
			wants: []string{`step "gate"`, "${steps.verify.outputs.verdict}", `data of the untrusted step "verify"`},
		},
		{
			name: "untrusted true with secrets in a DAG with an agent.run step",
			yaml: trustSecrets + `
steps:
  - id: code
    action: agent.run
    with:
      prompt: hello
      provider: claude
  - id: push
    depends: [code]
    untrusted: true
    secrets: [GIT_TOKEN]
    run: echo hi
`,
			wants: []string{`untrusted step "push"`, "cannot have the key secrets"},
		},
		{
			name: "secrets on a step that is untrusted by default",
			yaml: trustSecrets + `
steps:
` + trustAgentStep + `
  - id: push
    depends: [code]
    secrets: [GIT_TOKEN]
    run: echo hi
`,
			wants: []string{"field 'steps[1].secrets'", secretsUntrustedDefaultError},
		},
		{
			name: "empty secrets on a step that is untrusted by default",
			yaml: trustSecrets + `
steps:
` + trustAgentStep + `
  - id: push
    depends: [code]
    secrets: []
    run: echo hi
`,
			wants: []string{"field 'steps[1].secrets'", secretsUntrustedDefaultError},
		},
		{
			name: "secrets on a script step that is untrusted by default",
			yaml: trustSecrets + `
steps:
` + trustAgentStep + `
  - id: push
    depends: [code]
    secrets: [GIT_TOKEN]
    script: |
      echo hi
`,
			wants: []string{"field 'steps[1].secrets'", secretsUntrustedDefaultError},
		},
		{
			name: "secrets on a harness.run step that is untrusted by default",
			yaml: trustSecrets + `
steps:
` + trustAgentStep + `
  - id: push
    depends: [code]
    secrets: [GIT_TOKEN]
    action: harness.run
    with:
      provider: claude
      prompt: hello
`,
			wants: []string{"field 'steps[1].secrets'", secretsUntrustedDefaultError},
		},
		{
			name: "secrets on a handler step that is untrusted by default",
			yaml: trustSecrets + `
steps:
` + trustAgentStep + `
handler_on:
  exit:
    secrets: [GIT_TOKEN]
    run: echo hi
`,
			wants: []string{"field 'handler_on.exit.secrets'", secretsUntrustedDefaultError},
		},
		{
			name: "untrusted false on an action in a DAG with an agent.run step",
			yaml: `
steps:
  - id: code
    action: agent.run
    with:
      prompt: hello
      provider: claude
  - id: log
    depends: [code]
    untrusted: false
    action: log.write
    with:
      message: hi
`,
			wants: []string{"untrusted is valid only on a step with run, command or script"},
		},
		{
			name: "secret reference in a step that is untrusted by default",
			yaml: trustSecrets + `
steps:
  - id: code
    action: agent.run
    with:
      prompt: hello
      provider: claude
  - id: verify
    depends: [code]
    run: echo ${GIT_TOKEN}
`,
			wants: []string{`step "verify"`, `"GIT_TOKEN"`, "does not get"},
		},
		{
			name: "untrusted false on an agent.run step with a CLI provider",
			yaml: `
steps:
  - id: code
    untrusted: false
    action: agent.run
    with:
      prompt: hello
      provider: claude
`,
			wants: []string{"always untrusted", "remove untrusted: false"},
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
			// The default makes the body step producer untrusted, and a later
			// body step can refer to its output (Spec 018).
			name: "output of a body step untrusted by default in a later body step",
			yaml: `
steps:` + trustAgentStep + `
  - id: each
    depends: [code]
    foreach:
      items: [a]
      steps:
        - id: producer
          run: echo "verdict=ok" > "$DAGU_OUTPUT_FILE"
          outputs:
            - name: verdict
        - id: consumer
          depends: [producer]
          run: echo '${steps.producer.outputs.verdict}'
`,
			wants: []string{"field 'steps[1].foreach.steps[1].run'", `data of the untrusted step "producer"`},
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
			name: "secrets on an untrusted step",
			yaml: trustSecrets + `
steps:
  - id: verify
    untrusted: true
    secrets: [GIT_TOKEN]
    run: ./test.sh
`,
			wants: []string{`untrusted step "verify"`, "cannot have the key secrets"},
		},
		{
			name: "reference in an untrusted step",
			yaml: trustSecrets + `
steps:
  - id: verify
    untrusted: true
    run: echo $GIT_TOKEN
`,
			wants: []string{`step "verify"`, `"GIT_TOKEN"`, "does not get"},
		},
		{
			name: "untrusted on an action",
			yaml: `
steps:
  - id: log
    untrusted: true
    action: log.write
    with:
      message: hi
`,
			wants: []string{"untrusted is valid only on a step with run, command or script"},
		},
		{
			name: "untrusted false on an action",
			yaml: `
steps:
  - id: log
    untrusted: false
    action: log.write
    with:
      message: hi
`,
			wants: []string{"untrusted is valid only on a step with run, command or script"},
		},
		{
			name: "untrusted with container",
			yaml: `
steps:
  - id: verify
    untrusted: true
    container: { image: alpine }
    run: ./test.sh
`,
			wants: []string{"untrusted is not valid on a step with container"},
		},
		{
			name: "untrusted in a DAG with a container",
			yaml: `
container: { image: alpine }
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
`,
			wants: []string{"container of the DAG"},
		},
		{
			name: "untrusted in defaults",
			yaml: `
defaults:
  untrusted: true
steps:
  - run: echo hi
`,
			wants: []string{"defaults.untrusted", `the key "untrusted" is not valid in defaults; set it on each step`},
		},
		{
			name: "untrusted on a foreach body step",
			yaml: `
steps:
  - id: each
    foreach:
      items: [a, b]
      steps:
        - id: body
          untrusted: true
          run: echo ${foreach.item}
`,
			wants: []string{"foreach.steps[0].untrusted", `the key "untrusted" is not valid in a step of foreach.steps`},
		},
		{
			name: "untrusted on a step with nodes",
			yaml: `
steps:
  - id: verify
    untrusted: true
    nodes: [web]
    run: ./test.sh
`,
			wants: []string{"untrusted is valid only on a step with run, command or script"},
		},
		{
			name: "untrusted on a step that the DAG ssh runs",
			yaml: `
ssh:
  user: bot
  host: example.com
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
`,
			wants: []string{"untrusted is valid only on a step with run, command or script"},
		},
		{
			name: "untrusted on a foreach step",
			yaml: `
steps:
  - id: each
    untrusted: true
    foreach:
      items: [a, b]
      steps:
        - id: body
          run: echo ${foreach.item}
`,
			wants: []string{"untrusted is valid only on a step with run, command or script"},
		},
		{
			name: "untrusted handler step with secrets",
			yaml: trustSecrets + `
steps:
  - id: build
    run: echo hi
handler_on:
  exit:
    untrusted: true
    secrets: [GIT_TOKEN]
    run: ./cleanup.sh
`,
			wants: []string{"field 'handler_on.exit.secrets'", "cannot have the key secrets"},
		},
		{
			name: "untrusted on a step of an agent DAG",
			yaml: `
type: agent
llm:
  provider: anthropic
  model: claude-opus-5
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
tasks:
  - name: verified
    description: The tests pass.
`,
			wants: []string{"field 'steps[0].untrusted'", `step "verify": untrusted steps are not supported in an agent DAG yet`},
		},
		{
			name: "output of an untrusted step in the command of a trusted step",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
  - id: gate
    depends: [verify]
    run: echo ${steps.verify.outputs.verdict}
`,
			wants: []string{"field 'steps[1].run'", `step "gate" refers to ${steps.verify.outputs.verdict}, data of the untrusted step "verify"`, "whole value of an env entry"},
		},
		{
			name: "output variable of an untrusted step in a script",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    output: RESULT
  - id: gate
    depends: [verify]
    script: |
      echo ${verify.output}
`,
			wants: []string{`step "gate" refers to ${verify.output}, data of the untrusted step "verify"`},
		},
		{
			name: "output of an untrusted step in a handler command",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
handler_on:
  exit:
    run: echo ${steps.verify.outputs.verdict}
`,
			wants: []string{"field 'handler_on.exit.run'", `data of the untrusted step "verify"`},
		},
		{
			// Without expected, the condition runs as a command.
			name: "output of an untrusted step in a command precondition",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
  - id: gate
    depends: [verify]
    preconditions:
      - condition: test ${steps.verify.outputs.verdict} = pass
    run: git push
`,
			wants: []string{"field 'steps[1].preconditions[0].condition'", `step "gate" refers to ${steps.verify.outputs.verdict}, data of the untrusted step "verify"`},
		},
		{
			// Dagu reads the text of an eval for command substitution.
			name: "output of an untrusted step in an eval",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
  - id: gate
    depends: [verify]
    preconditions:
      - eval: ${verify.outputs.verdict}
        expected: pass
    run: git push
`,
			wants: []string{"field 'steps[1].preconditions[0].eval'", `step "gate" refers to ${verify.outputs.verdict}, data of the untrusted step "verify"`},
		},
		{
			name: "output of an untrusted step in a command repeat condition",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
  - id: wait
    depends: [verify]
    run: sleep 1
    repeat_policy:
      repeat: until
      condition: test ${steps.verify.outputs.verdict} = pass
      limit: 3
`,
			wants: []string{"field 'steps[1].repeat_policy.condition'", `step "wait" refers to ${steps.verify.outputs.verdict}`},
		},
		{
			// The precondition of an untrusted step runs as the worker user.
			name: "output of an untrusted step in a command precondition of an untrusted step",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
  - id: fix
    depends: [verify]
    untrusted: true
    preconditions:
      - condition: test ${steps.verify.outputs.verdict} = fail
    run: ./fix.sh
`,
			wants: []string{"field 'steps[1].preconditions[0].condition'", `step "fix" refers to ${steps.verify.outputs.verdict}`},
		},
		{
			name: "output of an untrusted step in a command precondition of a handler",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
handler_on:
  exit:
    preconditions:
      - condition: test ${steps.verify.outputs.verdict} = pass
    run: ./cleanup.sh
`,
			wants: []string{"field 'handler_on.exit.preconditions[0].condition'", `data of the untrusted step "verify"`},
		},
		{
			name: "output of an untrusted step in a command precondition of a foreach body step",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
  - id: each
    depends: [verify]
    foreach:
      items: [a]
      steps:
        - id: body
          preconditions:
            - condition: test ${steps.verify.outputs.verdict} = pass
          run: echo ${foreach.item}
`,
			wants: []string{"field 'steps[1].foreach.steps[0].preconditions[0].condition'", `step "body" refers to ${steps.verify.outputs.verdict}`},
		},
		{
			name: "output of an untrusted step in the shell of a step",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
  - id: gate
    depends: [verify]
    with:
      shell: ${steps.verify.outputs.verdict}
    run: git push
`,
			wants: []string{"field 'steps[1].shell'", `step "gate" refers to ${steps.verify.outputs.verdict}`},
		},
		{
			name: "output of an untrusted step in a shell argument",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
  - id: gate
    depends: [verify]
    with:
      shell: bash
      shell_args: ["${steps.verify.outputs.verdict}"]
    run: git push
`,
			wants: []string{"field 'steps[1].shell_args[0]'", `step "gate" refers to ${steps.verify.outputs.verdict}`},
		},
		{
			name: "output of an untrusted step in an exec argument",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
  - id: gate
    depends: [verify]
    exec:
      command: python3
      args: ["-c", "${steps.verify.outputs.verdict}"]
`,
			wants: []string{"field 'steps[1].run'", `step "gate" refers to ${steps.verify.outputs.verdict}`},
		},
		{
			name: "output of an untrusted step in the command of a container",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
  - id: gate
    depends: [verify]
    container:
      image: alpine
      command: [sh, -c, "${steps.verify.outputs.verdict}"]
`,
			wants: []string{"field 'steps[1].container.command[2]'", `step "gate" refers to ${steps.verify.outputs.verdict}`},
		},
		{
			// A command condition gets the value written into its text.
			name: "output variable of an untrusted step in a command precondition",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    output: VERDICT
  - id: push
    depends: [verify]
    preconditions:
      - condition: test "${VERDICT}" = pass
    run: git push
`,
			wants: []string{"field 'steps[1].preconditions[0].condition'", `step "push" refers to the variable "VERDICT", data of the untrusted step "verify": read it as "$VERDICT"`},
		},
		{
			name: "output variable of an untrusted step in an eval",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    output: VERDICT
  - id: push
    depends: [verify]
    preconditions:
      - eval: $VERDICT
        expected: pass
    run: git push
`,
			wants: []string{"field 'steps[1].preconditions[0].eval'", `step "push" refers to the variable "VERDICT"`},
		},
		{
			// Dagu leaves a name to the shell only for sh, bash and the like.
			name: "output variable of an untrusted step in a python script",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    output: VERDICT
  - id: push
    depends: [verify]
    shell: python3
    script: print("$VERDICT")
`,
			wants: []string{"field 'steps[1].run'", `step "push" refers to the variable "VERDICT"`},
		},
		{
			// A step with no shell runs in the shell of the DAG.
			name: "output variable of an untrusted step in a script that the DAG shell runs",
			yaml: `
shell: python3
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    output: VERDICT
  - id: push
    depends: [verify]
    script: print("$VERDICT")
`,
			wants: []string{"field 'steps[1].run'", `step "push" refers to the variable "VERDICT"`},
		},
		{
			// Dagu resolves a path into a variable itself, even for bash.
			name: "path into the output variable of an untrusted step in a bash run",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    output: VERDICT
  - id: push
    depends: [verify]
    with:
      shell: bash
    run: test "${VERDICT.status}" = pass
`,
			wants: []string{"field 'steps[1].run'", `step "push" refers to the variable "VERDICT"`},
		},
		{
			name: "env variable set from an untrusted output in a command precondition",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
  - id: push
    depends: [verify]
    env:
      - RAW: ${steps.verify.outputs.verdict}
      - COPY: ${RAW}
    preconditions:
      - condition: test "$COPY" = pass
    run: git push
`,
			wants: []string{"field 'steps[1].preconditions[0].condition'", `step "push" refers to the variable "COPY", data of the untrusted step "verify"`},
		},
		{
			name: "foreach env set from an untrusted output in a body precondition",
			yaml: `
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    output: VERDICT
  - id: each
    depends: [verify]
    env:
      - V: ${VERDICT}
    foreach:
      items: [a]
      steps:
        - id: body
          preconditions:
            - condition: test "$V" = pass
          run: echo ${foreach.item}
`,
			wants: []string{"field 'steps[1].foreach.steps[0].preconditions[0].condition'", `step "body" refers to the variable "V"`},
		},
		{
			// A remote agent runs on another host, where no restricted user
			// applies.
			name: "untrusted on a step with a remote harness",
			yaml: `
harnesses:
  adapter:
    protocol: acp
    transport: websocket
    url: wss://agent.example/acp
    cwd: /remote/workspace
steps:
  - id: ask
    untrusted: true
    action: harness.run
    with:
      provider: adapter
      prompt: hello
`,
			wants: []string{"field 'steps[0].untrusted'", `untrusted step "ask" cannot use the harness "adapter", which connects to a remote agent`},
		},
		{
			// The key comes from the template of a custom action, so the body
			// step has no key of its own.
			name: "untrusted from an action template on a foreach body step",
			yaml: `
actions:
  myorg.verify:
    input_schema: {type: object}
    template:
      untrusted: true
      run: ./test.sh
steps:
  - id: each
    foreach:
      items: [a]
      steps:
        - action: myorg.verify
`,
			wants: []string{"steps[0].foreach.steps[0].untrusted", `the key "untrusted" is not valid in a step of foreach.steps`},
		},
		{
			// untrusted: false from a template would let a body step escape
			// the default of a DAG with an agent.run step.
			name: "untrusted false from an action template on a foreach body step",
			yaml: `
actions:
  myorg.verify:
    input_schema: {type: object}
    template:
      untrusted: false
      run: ./test.sh
steps:` + trustAgentStep + `
  - id: each
    depends: [code]
    foreach:
      items: [a]
      steps:
        - action: myorg.verify
`,
			wants: []string{"steps[1].foreach.steps[0].untrusted", `the key "untrusted" is not valid in a step of foreach.steps`},
		},
		{
			name: "untrusted from an action template on a nested foreach body step",
			yaml: `
actions:
  myorg.verify:
    input_schema: {type: object}
    template:
      untrusted: true
      run: ./test.sh
steps:
  - id: outer
    foreach:
      items: [a]
      steps:
        - id: inner
          foreach:
            items: [b]
            steps:
              - action: myorg.verify
`,
			wants: []string{"steps[0].foreach.steps[0].foreach.steps[0].untrusted", `the key "untrusted" is not valid in a step of foreach.steps`},
		},
		{
			name: "untrusted is a boolean",
			yaml: `
steps:
  - id: verify
    untrusted: "yes"
    run: ./test.sh
`,
			wants: []string{"untrusted"},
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

// The loader marks the steps with untrusted: true, and such a step makes the
// step scope: it gets no secret, and a step with no list gets none either.
func TestStepTrustBuildUntrusted(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(trustSecrets+`
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
  - id: script
    untrusted: true
    script: ./test.sh
  - id: agent
    untrusted: true
    action: harness.run
    with:
      provider: claude
      prompt: fix the tests
  - id: opted_out
    untrusted: false
    run: echo hi
  - id: plain
    run: echo hi
`))
	require.NoError(t, err)
	untrusted := map[string]bool{}
	for _, step := range dag.Steps {
		untrusted[step.Name] = step.Untrusted
	}
	assert.Equal(t, map[string]bool{"verify": true, "script": true, "agent": true, "opted_out": false, "plain": false}, untrusted)
	assert.True(t, dag.SecretStepScope)
	assert.False(t, dag.SecretScopeOf(dag.Steps[0]).Allows("GIT_TOKEN"), "an untrusted step gets no secret")
	assert.False(t, dag.SecretScopeOf(dag.Steps[4]).Allows("GIT_TOKEN"), "a step with no list gets no secret")
}

// Spec 103, "The key": a handler step that runs a process can be untrusted.
// It makes the step scope and the run a run with an untrusted step.
func TestStepTrustUntrustedHandler(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(trustSecrets+`
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: git push
handler_on:
  failure:
    untrusted: true
    run: ./collect-logs.sh
`))
	require.NoError(t, err)
	require.NotNil(t, dag.HandlerOn.Failure)
	assert.True(t, dag.HandlerOn.Failure.Untrusted)
	assert.True(t, dag.HasUntrustedStep())
	assert.False(t, dag.SecretScopeOf(*dag.HandlerOn.Failure).Allows("GIT_TOKEN"), "an untrusted handler gets no secret")
}

// Spec 104, "The two allowed forms": a trusted step reads an output of an
// untrusted step as the whole value of an env entry and uses the variable in
// its command. An output of a trusted step stays valid in a command, and a
// condition with expected compares the output and runs nothing. The output:
// variable of an untrusted step is valid as "$NAME" in a run that bash runs.
func TestUntrustedOutputThroughEnv(t *testing.T) {
	t.Parallel()

	_, err := spec.LoadYAML(t.Context(), []byte(`
steps:
  - id: verify
    untrusted: true
    run: ./test.sh
    outputs:
      - name: verdict
  - id: probe
    untrusted: true
    run: ./probe.sh
    output: PROBE
  - id: count
    run: echo 3
    outputs:
      - name: total
  - id: gate
    depends: [verify, probe, count]
    env:
      - VERDICT: ${steps.verify.outputs.verdict}
    preconditions:
      - condition: ${steps.verify.outputs.verdict}
        expected: pass
    with:
      shell: bash
    run: printf '%s %s %s' "$VERDICT" "$PROBE" ${steps.count.outputs.total}
    repeat_policy:
      repeat: until
      condition: ${steps.verify.outputs.verdict}
      expected: pass
      limit: 2
`))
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

// The loader keeps the list, marks the untrusted steps, and computes the step
// scope once, also in a DAG with an agent.run step.
func TestStepTrustBuildUntrustedAgentDAG(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), trustSecrets+`
steps:
  - id: clone
    untrusted: false
    secrets: [GIT_TOKEN]
    run: echo "$GIT_TOKEN" > /dev/null
  - id: verify
    depends: [clone]
    untrusted: true
    run: ./test.sh
  - id: code
    depends: [verify]
    action: agent.run
    with:
      prompt: hello
      provider: claude
  - id: plain
    depends: [code]
    run: echo plain
handler_on:
  exit:
    untrusted: false
    secrets: [API_KEY]
    run: echo "${API_KEY}" > /dev/null
`)
	requireRefusedOnly(t, err)
	assert.True(t, dag.SecretStepScope)
	require.Len(t, dag.Steps, 4)
	assert.Equal(t, []string{"GIT_TOKEN"}, dag.Steps[0].Secrets)
	assert.False(t, dag.Steps[0].Untrusted)
	assert.True(t, dag.Steps[1].Untrusted)
	assert.True(t, dag.Steps[2].Untrusted, "an agent.run step with a CLI provider is untrusted")
	assert.Nil(t, dag.Steps[3].Secrets)
	require.NotNil(t, dag.HandlerOn.Exit)
	assert.Equal(t, []string{"API_KEY"}, dag.HandlerOn.Exit.Secrets)

	assert.False(t, dag.SecretScopeOf(dag.Steps[3]).Allows("GIT_TOKEN"), "a step with no list gets no secret")
	assert.True(t, dag.SecretScopeOf(dag.Steps[0]).Allows("GIT_TOKEN"))
	assert.False(t, dag.SecretScopeOf(dag.Steps[0]).Allows("API_KEY"))
	assert.False(t, dag.SecretScopeOf(dag.Steps[1]).Allows("GIT_TOKEN"))
}

const trustAgentStep = `
  - id: code
    action: agent.run
    with:
      prompt: hello
      provider: claude
`

// Spec 103, "Default of the key": in a DAG that has an agent.run step, a step
// that runs a process is untrusted unless it has untrusted: false. Secrets do
// not change the default. A step with another action keeps the value false.
func TestStepTrustAgentDefault(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), trustSecrets+`
steps:
`+trustAgentStep+`
  - id: shell
    depends: [code]
    run: echo plain
  - id: command
    depends: [code]
    command: echo plain
  - id: script
    depends: [code]
    script: |
      echo plain
  - id: harness
    depends: [code]
    action: harness.run
    with:
      provider: claude
      prompt: hello
  - id: explicit_true
    depends: [code]
    untrusted: true
    run: echo plain
  - id: explicit_false
    depends: [code]
    untrusted: false
    run: echo plain
  - id: listed_false
    depends: [code]
    untrusted: false
    secrets: [GIT_TOKEN]
    run: echo plain
  - id: action
    depends: [code]
    action: log.write
    with:
      message: hi
  - id: each
    depends: [code]
    foreach:
      items: [a, b]
      steps:
        - id: body
          run: echo ${foreach.item}
handler_on:
  exit:
    run: echo exit
`)
	requireRefusedOnly(t, err)

	untrusted := map[string]bool{}
	for _, step := range dag.Steps {
		untrusted[step.Name] = step.Untrusted
	}
	assert.Equal(t, map[string]bool{
		"code":           true,
		"shell":          true,
		"command":        true,
		"script":         true,
		"harness":        true,
		"explicit_true":  true,
		"explicit_false": false,
		"listed_false":   false,
		"action":         false,
		"each":           false,
	}, untrusted)

	var each *ir.Step
	for i := range dag.Steps {
		if dag.Steps[i].Name == "each" {
			each = &dag.Steps[i]
		}
	}
	require.NotNil(t, each)
	require.Len(t, each.Foreach.Steps, 1)
	assert.True(t, each.Foreach.Steps[0].Untrusted, "a body step cannot opt out")
	require.NotNil(t, dag.HandlerOn.Exit)
	assert.True(t, dag.HandlerOn.Exit.Untrusted, "a handler step is a step of the DAG")

	// The effective value is the stored value.
	data, err := json.Marshal(dag)
	require.NoError(t, err)
	var stored ir.DAG
	require.NoError(t, json.Unmarshal(data, &stored))
	for i := range stored.Steps {
		assert.Equal(t, dag.Steps[i].Untrusted, stored.Steps[i].IsUntrusted(), "step %s", stored.Steps[i].Name)
	}
	assert.False(t, dag.SecretScopeOf(dag.Steps[1]).Allows("GIT_TOKEN"), "an untrusted step gets no secret")
	assert.True(t, dag.SecretScopeOf(dag.Steps[7]).Allows("GIT_TOKEN"))
}

// In a DAG that has an agent.run step, a step that lists secrets and has
// untrusted: false runs as the process user and keeps its secrets. A step with
// an action that runs no local process lists secrets with no key.
func TestStepTrustAgentSecretsOptOut(t *testing.T) {
	t.Parallel()

	dag, err := loadAgentRun(t, t.TempDir(), trustSecrets+`
steps:
`+trustAgentStep+`
  - id: push
    depends: [code]
    untrusted: false
    secrets: [GIT_TOKEN]
    run: echo "$GIT_TOKEN" > /dev/null
  - id: nothing
    depends: [code]
    untrusted: false
    secrets: []
    run: echo hi
  - id: checkout
    depends: [code]
    secrets: [API_KEY]
    action: log.write
    with:
      message: hi
  - id: child
    depends: [code]
    secrets: [API_KEY]
    call: child-dag
  - id: chat
    depends: [code]
    secrets: [API_KEY]
    action: chat.completion
    with:
      provider: local
      model: m
      prompt: hi
handler_on:
  exit:
    untrusted: false
    secrets: [GIT_TOKEN]
    run: echo exit
`)
	requireRefusedOnly(t, err)
	require.Len(t, dag.Steps, 6)
	push := dag.Steps[1]
	assert.False(t, push.Untrusted)
	assert.Equal(t, []string{"GIT_TOKEN"}, push.Secrets)
	assert.True(t, dag.SecretScopeOf(push).Allows("GIT_TOKEN"))
	assert.False(t, dag.SecretScopeOf(push).Allows("API_KEY"))
	assert.False(t, dag.Steps[2].Untrusted)
	for _, i := range []int{3, 4, 5} {
		assert.False(t, dag.Steps[i].Untrusted, "step %s runs no local process", dag.Steps[i].Name)
		assert.Equal(t, []string{"API_KEY"}, dag.Steps[i].Secrets)
	}
	require.NotNil(t, dag.HandlerOn.Exit)
	assert.False(t, dag.HandlerOn.Exit.Untrusted)
	assert.Equal(t, []string{"GIT_TOKEN"}, dag.HandlerOn.Exit.Secrets)
}

// In a DAG with no agent.run step, secrets with no key is valid: the key
// decides alone, and the step gets its secrets.
func TestStepTrustNoAgentSecrets(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(trustSecrets+`
steps:
  - id: push
    secrets: [GIT_TOKEN]
    run: echo "$GIT_TOKEN" > /dev/null
  - id: empty
    secrets: []
    run: echo hi
`))
	require.NoError(t, err)
	assert.False(t, dag.Steps[0].Untrusted)
	assert.Equal(t, []string{"GIT_TOKEN"}, dag.Steps[0].Secrets)
	assert.False(t, dag.Steps[1].Untrusted)
}

// A DAG with no agent.run step keeps the old default: a step is untrusted only
// with untrusted: true. A sub-DAG step does not make its parent an agent DAG.
func TestStepTrustNoAgentDefault(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(`
steps:
  - id: plain
    run: echo plain
  - id: marked
    depends: [plain]
    untrusted: true
    run: echo marked
  - id: opened
    depends: [plain]
    untrusted: false
    run: echo opened
  - id: child
    depends: [plain]
    call: child-dag
`))
	require.NoError(t, err)
	assert.False(t, dag.Steps[0].Untrusted)
	assert.True(t, dag.Steps[1].Untrusted)
	assert.False(t, dag.Steps[2].Untrusted)
	assert.False(t, dag.Steps[3].Untrusted)
	assert.True(t, dag.SecretStepScope, "the marked step makes the step scope")
}

// A handler of the base config keeps the key untrusted that it was written
// with, so untrusted: false keeps it trusted in a DAG with an agent.run step.
func TestStepTrustAgentDefaultBaseHandler(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte("steps:"+trustAgentStep),
		spec.WithBaseConfigContent([]byte(`
handler_on:
  exit:
    untrusted: false
    run: echo exit
`)), spec.WithAllowBuildErrors())
	require.NoError(t, err)
	requireRefusedOnly(t, errors.Join(dag.BuildErrors...))
	require.NotNil(t, dag.HandlerOn.Exit)
	assert.False(t, dag.HandlerOn.Exit.IsUntrusted())
}

// A DAG with no agent.run step gets the errors of Spec 103 in the order of the
// steps, each step with its own errors together.
func TestStepTrustErrorOrder(t *testing.T) {
	t.Parallel()

	dag, err := spec.LoadYAML(t.Context(), []byte(trustSecrets+`
type: agent
llm:
  provider: anthropic
  model: claude-opus-5
steps:
  - id: push
    untrusted: true
    secrets: [GIT_TOKEN]
    run: ./push.sh
  - id: verify
    untrusted: true
    output: VERDICT
    run: ./test.sh
  - id: gate
    secrets: [NOPE, API_KEY, API_KEY]
    run: echo ${verify.output} ${GIT_TOKEN}
tasks:
  - name: done
    description: The tests pass.
`), spec.WithAllowBuildErrors())
	require.NoError(t, err)
	var got []string
	for _, buildErr := range dag.BuildErrors {
		got = append(got, buildErr.Error())
	}
	assert.Equal(t, []string{
		`field 'steps[0].untrusted': step "push": untrusted steps are not supported in an agent DAG yet`,
		`field 'steps[0].secrets': untrusted step "push" cannot have the key secrets (value: [GIT_TOKEN])`,
		`field 'steps[1].untrusted': step "verify": untrusted steps are not supported in an agent DAG yet`,
		`field 'steps[2].secrets': step "gate": the list secrets names "NOPE", which the secrets block of the DAG does not declare (value: NOPE)`,
		`field 'steps[2].secrets': step "gate": the secret "API_KEY" occurs two times in the list secrets (value: API_KEY)`,
		`field 'steps[2].run': step "gate" refers to ${verify.output}, data of the untrusted step "verify": make it the whole value of an env entry, and read it as "$NAME" in a run that sh or bash runs on this host`,
		`field 'steps[2].run': step "gate" refers to the secret "GIT_TOKEN", which it does not get; add GIT_TOKEN to the secrets of the step`,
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
    with: { provider: claude, prompt: review }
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
		"field 'steps.review.action': " + agentRunRefused,
	}, got)
}

// In a DAG with an agent.run step, a step that runs its process in a container
// or on another host is refused: Spec 103 does not yet say whether such a step
// is trusted. The same step in a DAG without agent.run does not get the error.
func TestStepTrustAgentRunRemoteSteps(t *testing.T) {
	t.Parallel()

	const remoteHarness = `
harnesses:
  adapter:
    protocol: acp
    transport: websocket
    url: wss://agent.example/acp
    cwd: /remote/workspace
`
	for _, tc := range []struct{ name, head, step, path, where string }{
		{"step container", "", "    container: { image: alpine }\n    run: make\n", "steps[1]", "in a container"},
		{"docker.run", "", "    action: docker.run\n    with: { image: alpine, command: make }\n", "steps[1]", "in a container"},
		{"container.run", "", "    action: container.run\n    with: { image: alpine, command: make }\n", "steps[1]", "in a container"},
		{"DAG container", "container: { image: alpine }\n", "    run: make\n", "steps[1]", "in a container"},
		{"kubernetes.run", "", "    action: kubernetes.run\n    with: { image: alpine, command: make }\n", "steps[1]", "in a Kubernetes pod"},
		{"ssh.run", "", "    action: ssh.run\n    with: { host: app, command: make }\n", "steps[1]", "on another host over SSH"},
		{"DAG ssh", "ssh: { host: app, user: deploy }\n", "    run: make\n", "steps[1]", "on another host over SSH"},
		{"nodes", "", "    nodes: web\n    run: make\n", "steps[1]", "on the nodes of the inventory"},
		{"trusted remote harness", remoteHarness, "    untrusted: false\n    action: harness.run\n    with: { provider: adapter, prompt: hello }\n", "steps[1]", `through the remote agent of the harness "adapter"`},
		{"remote harness with no key", remoteHarness, "    action: harness.run\n    with: { provider: adapter, prompt: hello }\n", "steps[1]", `through the remote agent of the harness "adapter"`},
		{"foreach body", "", "    foreach:\n      items: [a]\n      steps:\n        - id: body\n          container: { image: alpine }\n          run: make\n", "steps[1].foreach.steps[0]", "in a container"},
		{"remote harness in a foreach body", remoteHarness, "    foreach:\n      items: [a]\n      steps:\n        - id: body\n          action: harness.run\n          with: { provider: adapter, prompt: hello }\n", "steps[1].foreach.steps[0]", `through the remote agent of the harness "adapter"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			name := "build"
			if tc.path != "steps[1]" {
				name = "body"
			}
			want := "field '" + tc.path + "': step \"" + name + "\" runs its process " + tc.where +
				", which a DAG with an agent.run step does not support yet"
			_, err := loadAgentRun(t, t.TempDir(), tc.head+"steps:"+trustAgentStep+"  - id: build\n"+tc.step)
			require.Error(t, err)
			assert.Contains(t, err.Error(), want)

			_, err = loadAgentRun(t, t.TempDir(), tc.head+"steps:\n  - id: code\n    run: echo code\n  - id: build\n"+tc.step)
			if err != nil {
				assert.NotContains(t, err.Error(), "agent.run")
			}
		})
	}
}

// The output of a body step is data of an untrusted step only in its own body
// (Spec 018, "Body Step Scope"): a step of the same name in another body that
// runs no process stays trusted.
func TestStepTrustBodyOutputScope(t *testing.T) {
	t.Parallel()

	_, err := loadAgentRun(t, t.TempDir(), "steps:"+trustAgentStep+`
  - id: first
    depends: [code]
    foreach:
      items: [a]
      steps:
        - id: producer
          run: echo "verdict=ok" > "$DAGU_OUTPUT_FILE"
          outputs:
            - name: verdict
  - id: second
    depends: [code]
    foreach:
      items: [a]
      steps:
        - id: producer
          call: child-dag
        - id: consumer
          depends: [producer]
          run: echo '${steps.producer.outputs.verdict}'
`)
	requireRefusedOnly(t, err)
}
